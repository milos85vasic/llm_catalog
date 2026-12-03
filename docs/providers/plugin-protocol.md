# External provider protocol — normative specification

Protocol identifier: `llm-catalog.provider.v1`

This document is the contract between this catalogue and an out-of-process provider written
in any language. It is normative: it is derived from `pkg/plugin` (`protocol.go`, `client.go`,
`server.go`, `conformance.go`), and the conformance suite in `pkg/plugin/conformance.go` is the
executable form of it. If this document and that suite disagree, the suite is right and this
document is a bug.

A provider is a program that:

1. creates a Unix stream socket at a path the operator configures,
2. reads newline-delimited JSON requests from it, one per connection or several in sequence,
3. writes exactly one newline-delimited JSON response line per request,
4. answers `describe` and `health` always, and answers the four capability methods it declares.

Nothing else is required. There is no handshake, no authentication, no TLS, no header, no
length prefix, and no negotiation. The provider needs no library from this repository.

## 1. Transport

| Property | Value |
|---|---|
| Socket family | Unix stream socket (`AF_UNIX`, `SOCK_STREAM`), filesystem path |
| Transport modes | local only. No TCP, no TLS, no remote host |
| Who listens | the provider |
| Who dials | this service (`net.Dialer` with network `"unix"`, address = configured socket path) |
| Who decides the path | the operator's configuration; the provider creates it |
| Concurrency | the service may open several connections concurrently |

The provider owns the socket file: creating it (and removing a stale one from a previous run)
is the provider's job. The Go reference host does **not** create the socket — `plugin.Serve`
takes an existing `net.Listener` and only closes it. A provider should remove a stale socket
path before binding; `pkg/plugin/testdata/plugin/main.go` does exactly that.

Practical limit: a Linux `sun_path` is about 108 bytes. Keep the configured socket path short.

## 2. Framing

| Rule | Detail |
|---|---|
| Encoding | one JSON object per line, UTF-8 |
| Terminator | a single `0x0A` (`\n`) after each object |
| CRLF | a trailing `\r\n` is accepted on read (`\n` and a preceding `\r` are stripped, one each) |
| Maximum line | **1 048 576 bytes (1 MiB) including the terminating newline** (`plugin.MaxLineBytes`); the largest JSON body that fits is therefore 1 048 575 bytes |
| Length prefix | none |
| Ordering | one request is answered by exactly one response, on the same connection, in the order requests arrived |

The line cap exists because newline framing has no length prefix: without it a peer could be
asked to buffer an unbounded line. Payloads are deliberately small — artwork is passed as URLs,
never as bytes — so 1 MiB is generous headroom.

### What happens when the framing is broken

Both sides treat a framing break as a **protocol violation**, never as a silent success or a
retry.

Framing breaks are:

- a line that exceeds 1 048 576 bytes,
- a connection closed after one or more bytes but before the terminating newline,
- a line that is not valid JSON,
- a response whose `id` does not match the request's `id`,
- a response carrying both `result` and `error`, or neither,
- an error body with an empty `code`.

A provider must, on an oversized or truncated request line, either close the connection or
answer with an error line (`protocol_violation` or `invalid_request`), and must never answer
with a result. The Go reference host writes
`{"id":0,"error":{"code":"protocol_violation","message":"…"}}` and then closes the connection:
after a truncated or oversized line there is no way to know where the next request begins, so
the connection cannot be trusted again. This service's client reports the same conditions as an
error satisfying `errors.Is(err, plugin.ErrProtocolViolation)`.

An **empty or whitespace-only request line** is not a framing break: the reference host answers
`{"id":0,"error":{"code":"invalid_request","message":"empty request line"}}` and keeps the
connection open.

### UTF-8 and escaping

- Send valid UTF-8. Invalid byte sequences are **not rejected**: Go's JSON decoder silently
  replaces them with U+FFFD, so a mangled title is returned to callers as `caf�` rather than as
  an error. This is a sharp edge, not a permission.
- This service's own output escapes `<`, `>`, and `&` as `\u003c`, `\u003e`, `\u0026` because it
  serialises with Go's `encoding/json`. A provider does not need to do the same: the reader
  accepts ordinary JSON, so raw `<`, `>` and `&` in a provider's output are fine.
- Non-ASCII characters pass through as UTF-8.
- No JSON extension is used: no comments, no trailing commas, no `NaN`, no `Infinity`.

### Connections in practice

This service's client **opens a fresh connection for every call and closes it afterwards**,
because a local Unix connect costs microseconds and a per-call connection means a call that
timed out or broke the framing cannot desynchronise the next one.

Consequences a provider must accept:

- It must not require a connection to stay open. Closing after one response is legal.
- It must be able to serve several connections concurrently.
- It must not rely on a second request arriving on the same connection — the client never sends
  one. (The Go reference host loops and accepts many requests per connection; that is
  permitted, not required.)
- If it writes more than one response line for a request, the extra lines are discarded when
  the client closes the connection.

## 3. Request envelope

One JSON object per line, from this service to the provider.

| Field | Type | Mandatory | JSON |
|---|---|---|---|
| `protocol` | string | yes, on every request | `"protocol"` |
| `id` | unsigned integer (uint64) | yes | `"id"` |
| `method` | string | yes | `"method"` |
| `params` | JSON object | no | `"params"`, omitted entirely when the method takes none |

Rules:

- `protocol` must equal `llm-catalog.provider.v1` exactly. It is repeated on **every** request,
  not negotiated once, so a peer that is accidentally talking to the wrong socket finds out on
  the first call. The reference host answers any other value with `invalid_request` and does so
  **before** looking at `method`.
- `id` is chosen by the caller and must be echoed **unchanged**. The caller rejects a response
  whose `id` differs, which is how a desynchronised or one-line-late peer is caught. Values
  start at 1 for each client instance, so a provider must not assume `0`, and must use 0 only
  when it genuinely cannot know the id (an unparseable line).
- `id` must be a bare JSON number that fits in an unsigned 64-bit integer. `1.5` and `"7"` both
  fail to parse.
- `params` is absent for `describe` and `health`. For the other methods it is always an object,
  and it is the payload documented per method in section 5.
- Unknown fields in the envelope **must be ignored** by the provider, so a future protocol
  version can add fields without breaking implementations.

## 4. Response envelope

One JSON object per line, from the provider to this service.

| Field | Type | Mandatory | JSON |
|---|---|---|---|
| `id` | unsigned integer (uint64) | yes | `"id"` — the request's id, unchanged |
| `result` | JSON value, shape depends on method | exactly one of `result` / `error` | `"result"`, omitted when absent |
| `error` | object `{code, message}` | exactly one of `result` / `error` | `"error"`, omitted when absent |

Error body:

| Field | Type | Mandatory | JSON |
|---|---|---|---|
| `code` | string | yes, non-empty | `"code"` |
| `message` | string | yes, non-empty in practice | `"message"` |

The conformance suite fails an error response whose `message` is empty, on the grounds that a
human cannot act on a bare code. Nothing in this service branches on `message`; callers branch
on `code` only. A provider may word the message however it likes, and should put the real text
there — a provider author debugging their own process needs it.

### Sharp edges in the response envelope

- **`"result": null` is accepted, not rejected.** It decodes as a zero-value result. For
  `search` that means "no candidates"; for `details` it means a record with an empty title,
  which the conformance suite fails. Never use `null` to mean "no match" — use the
  `not_found` error code.
- `{}` (both fields absent) is a protocol violation.
- Sending both `result` and `error` is a protocol violation, even if the result is empty.
- An `error` object with `"code": ""` is a protocol violation.
- A `result` object may carry unknown fields; they are ignored.
- There is no `protocol` field in a response. A provider cannot signal a version mismatch back
  through the envelope; it signals it with `invalid_request`.

## 5. Methods

Six methods exist. `describe` and `health` are mandatory for every provider and require no
capability. The other four are governed by the manifest's `capabilities` list.

| Method | Purpose | Params | Result | Capability required |
|---|---|---|---|---|
| `describe` | return the manifest | none (no `params` field) | `Manifest` | none |
| `health` | report the provider's condition | none (no `params` field) | `HealthResult` | none |
| `search` | find candidates for a partially identified title | `SearchParams` | `SearchResult` | `search` |
| `details` | resolve one movie to a full record | `RefParams` | `DetailsResult` | `details` |
| `availability` | list streaming offers | `RefParams` | `AvailabilityResult` | `availability` |
| `artwork` | list images | `RefParams` | `ArtworkResult` | `artwork` |

Any other `method` string must be answered with `unknown_method`.

Every result body is a **JSON object**, never a bare array. Results are objects so a later
version can add a field (truncation flags, warnings) without breaking every peer — "an array
became an object" cannot be made backward compatible.

Order of checks, which decides the code a caller sees: the reference host checks
`protocol` first, then `method`, then the declared capability, then the params. So a foreign
protocol string on a known method yields `invalid_request`, and a declared-capability miss
yields `unsupported` rather than a complaint about the shape of the arguments.

### 5.1 `describe`

Purpose: return the manifest. The service cannot even name a provider without it, so it is
fetched at construction time and again whenever the caller wants to refresh it. The manifest is
expected to be stable for the life of the process; the reference host publishes it once and
serves that copy.

Request:

```
{"protocol":"llm-catalog.provider.v1","id":1,"method":"describe"}
```

Result: the manifest object itself — **not** wrapped in another object. See section 6.

Errors: `internal` if the provider cannot produce a manifest. A manifest that fails validation
is refused by this service's client (`plugin.ManifestError`, `errors.Is(err,
plugin.ErrInvalidManifest)`) and the provider is never adopted.

### 5.2 `health`

Purpose: report the provider's own condition. Called on demand; must not block, because the
caller is waiting with a timeout.

Request:

```
{"protocol":"llm-catalog.provider.v1","id":3,"method":"health"}
```

Result (`HealthResult`):

| Field | Type | Mandatory | Meaning |
|---|---|---|---|
| `state` | string | yes | one of `unknown`, `healthy`, `degraded`, `cooling_down`, `auth_failed`, `disabled` |
| `reason` | string | required when the provider is not usable | a human-actionable explanation |
| `retry_after` | string, RFC 3339 timestamp | no | when the provider expects to be usable again |

Behaviour of this service's client:

- A `state` outside the six values is not mapped to something convenient: it becomes `unknown`
  with a reason that quotes the offending value, e.g.
  `plugin reported unrecognised health state "busy" (reason given: "")`.
- An unparseable `retry_after` does not fail the call; the timestamp is dropped and the reason
  is annotated with the parse error.
- A transport failure is **not** returned as an error — the provider contract has no error
  return — it is reported as `degraded` with the real cause in `reason`. `degraded` rather than
  `cooling_down` is deliberate: this method does not decide policy, and the provider stays
  usable so a transient blip does not silently remove it from a run.
- A provider whose process is healthy but whose upstream is not should say `degraded` with the
  reason, not `internal` or a non-standard state.

### 5.3 `search`

Purpose: find candidates for an incompletely identified title.

Request params (`SearchParams`):

| Field | Type | Mandatory | JSON |
|---|---|---|---|
| `query` | `QueryDTO` object | yes | `"query"` |

`QueryDTO`:

| Field | Type | Mandatory | Notes |
|---|---|---|---|
| `title` | string | at least one of `title`, `tmdb_id`, `imdb_id` | always present in JSON, even when empty |
| `year` | integer | no | omitted when 0 |
| `imdb_id` | string | no | omitted when empty |
| `tmdb_id` | integer | no | omitted when 0 |
| `language` | string | no | omitted when empty |

A query with no title and no id has no answer, so it is rejected with `invalid_request`
(reference message: `params.query needs a title, tmdb_id or imdb_id`). `language` and `year`
alone do not satisfy the requirement.

Result (`SearchResult`):

| Field | Type | Mandatory | Notes |
|---|---|---|---|
| `candidates` | array of `CandidateDTO` | yes | always present; `[]` or `null` both decode as an empty list |

`CandidateDTO`:

| Field | Type | JSON | Notes |
|---|---|---|---|
| `provider_id` | string | `provider_id` | always present; when set, the conformance suite requires it to equal the manifest `id` |
| `provider_name` | string | `provider_name` | always present |
| `title` | string | `title` | always present; **must be non-empty** — a candidate with no title cannot be matched and fails conformance |
| `year` | integer | `year` | omitted when 0 |
| `tmdb_id` | integer | `tmdb_id` | omitted when 0 |
| `imdb_id` | string | `imdb_id` | omitted when empty |
| `overview` | string | `overview` | omitted when empty |
| `poster_url` | string | `poster_url` | omitted when empty; a URL, never image bytes |
| `score` | number (float64) | `score` | omitted when 0, so a genuine 0 is indistinguishable from absent |

`candidates` is an array of objects so a v1 peer can ignore fields it does not know. **This
service does not fill in `provider_id` or `provider_name`** on a candidate — whatever the
provider sends is what a caller sees. Send your own id and name, or send neither.

A search that finds nothing is documented in section 7; it is either an empty `candidates` list
or `not_found`, and both are healthy answers.

### 5.4 `details`

Purpose: resolve one specific movie to a full record.

Request params (`RefParams`) — identical shape for `details`, `availability` and `artwork`:

| Field | Type | Mandatory | JSON |
|---|---|---|---|
| `ref` | `RefDTO` object | yes | `"ref"` |

`RefDTO`:

| Field | Type | JSON | Notes |
|---|---|---|---|
| `tmdb_id` | integer | `tmdb_id` | omitted when 0 |
| `imdb_id` | string | `imdb_id` | omitted when empty |
| `simkl_id` | integer | `simkl_id` | omitted when 0 |
| `trakt_id` | integer | `trakt_id` | omitted when 0 |
| `watchmode_id` | integer | `watchmode_id` | omitted when 0 |
| `title` | string | `title` | omitted when empty |
| `year` | integer | `year` | omitted when 0 |

At least one of `tmdb_id`, `imdb_id`, `simkl_id`, `trakt_id`, `watchmode_id`, `title` is
required; `year` alone is not sufficient. Otherwise the answer is `invalid_request`
(reference message: `params.ref needs at least one identifier or a title`). Providers use
whichever identifiers they understand and ignore the rest.

Result (`DetailsResult`):

| Field | Type | Mandatory | Notes |
|---|---|---|---|
| `record` | `RecordDTO` object | yes | an object, never `null` in a success response |

`RecordDTO`:

| Field | Type | JSON | Notes |
|---|---|---|---|
| `title` | string | `title` | always present; **must be non-empty** |
| `original_title` | string | `original_title` | omitted when empty |
| `year` | integer | `year` | omitted when 0 |
| `overview` | string | `overview` | omitted when empty |
| `runtime` | integer (minutes) | `runtime` | omitted when 0 |
| `genres` | array of strings | `genres` | omitted when empty — an empty genre list is absent, not `[]` |
| `tmdb_id` | integer | `tmdb_id` | omitted when 0 |
| `imdb_id` | string | `imdb_id` | omitted when empty |
| `poster_url` | string | `poster_url` | omitted when empty |
| `backdrop_url` | string | `backdrop_url` | omitted when empty |
| `rating` | number (float64) | `rating` | omitted when 0 |

No match: see section 7. `{"record": null}` is **not** a no-match. It decodes into a zero-value
record, which this service returns as a non-nil record with an empty title, and the conformance
suite fails it. Use `{"error":{"code":"not_found","message":"…"}}`.

### 5.5 `availability`

Purpose: list where a movie can be streamed or bought.

Request: `RefParams`, exactly as `details`.

Result (`AvailabilityResult`):

| Field | Type | Mandatory | Notes |
|---|---|---|---|
| `offers` | array of `AvailabilityDTO` | yes | always present; `[]` or `null` both decode as an empty list |

`AvailabilityDTO`:

| Field | Type | JSON | Notes |
|---|---|---|---|
| `provider_name` | string | `provider_name` | always present; the streaming service's name, not your plugin id |
| `region` | string | `region` | omitted when empty; ISO 3166-1 alpha-2 country code |
| `offer_type` | string | `offer_type` | omitted when empty; e.g. `flatrate`, `buy`, `rent` |
| `price` | number (float64) | `price` | omitted when 0 |
| `currency` | string | `currency` | omitted when empty; e.g. `USD` |
| `url` | string | `url` | omitted when empty |

A known movie with no offers returns an **empty `offers` list** — that is a different answer
from "unknown movie", and both are healthy.

### 5.6 `artwork`

Purpose: list images for a movie.

Request: `RefParams`, exactly as `details`.

Result (`ArtworkResult`):

| Field | Type | Mandatory | Notes |
|---|---|---|---|
| `artwork` | array of `ArtworkDTO` | yes | always present; `[]` or `null` both decode as an empty list |

`ArtworkDTO`:

| Field | Type | JSON | Notes |
|---|---|---|---|
| `type` | string | `type` | always present; e.g. `poster`, `backdrop`; free-form |
| `url` | string | `url` | always present; a URL, never image bytes |
| `width` | integer | `width` | omitted when 0 |
| `height` | integer | `height` | omitted when 0 |
| `language` | string | `language` | omitted when empty |

A known movie with no images returns an empty list, which is a healthy answer.

## 6. The manifest

`describe`'s result is the manifest object, unwrapped:

| Field | Type | Mandatory | Rules |
|---|---|---|---|
| `id` | string | yes, non-empty | the stable key the catalogue records; must never change once shipped |
| `name` | string | yes, non-empty | human-readable name |
| `version` | string | yes, non-empty | the provider's own version; free-form, no ordering is imposed |
| `kind` | string | yes | one of `metadata`, `availability`, `artwork`, `llm` |
| `capabilities` | array of strings | yes, may be empty | subset of `search`, `details`, `availability`, `artwork` |
| `protocol` | string | yes | must equal `llm-catalog.provider.v1` |

Validation performed by this service's client (each failure is a `plugin.ManifestError`
naming the offending field, and the provider is not adopted):

| Condition | Result |
|---|---|
| `protocol` empty | rejected: `protocol is empty` |
| `protocol` ≠ `llm-catalog.provider.v1` | rejected, naming the value and the expected one |
| `id` empty | rejected |
| `name` empty | rejected |
| `version` empty | rejected |
| `kind` not one of the four | rejected, naming the value |
| a capability not in the known set | rejected, naming the value |
| capability `chat` | rejected explicitly: this protocol version carries no method for it |
| `capabilities` absent (`null`) or `[]` | **accepted** — a provider may declare nothing and still answer `describe`/`health` |

All six fields are always serialised by this service's encoder. A provider may omit
`capabilities`; the reference host's encoder would emit `null` for a nil list and `[]` for an
empty one, and both are accepted. `[]` is clearer.

`kind` is descriptive only. Selection happens by `capability`; two providers with the same
`kind` are not interchangeable, and a `kind` that looks odd next to the declared capabilities is
not rejected.

### What happens if a provider declares a capability it does not implement

Two things are enforced, and one is not:

- **Enforced:** this service refuses to call an undeclared capability at all. The check runs
  before the socket is touched, and the error satisfies
  `errors.Is(err, provider.ErrUnsupported)` — the same error a built-in provider produces — so a
  provider is never contacted to find out whether it can do something.
- **Enforced (reference host):** a request for an undeclared capability is answered
  `{"code":"unsupported"}` without calling the implementation, so an implementation is never
  asked for work the manifest did not promise.
- **Enforced (conformance):** a declared capability is exercised behaviourally. `search` with a
  known query must return candidates, `details` with a known ref must return a record with a
  title, and `details`/`availability`/`artwork` with a missing ref must be a healthy no-match. A
  declaration that always fails therefore fails conformance.
- **Not enforced at registration:** there is no method table on the wire, so "declares
  `availability` but has no availability implementation" cannot be detected structurally for a
  non-Go provider. It surfaces as a failing call, not as a refused registration. Do not rely on
  the manifest being policed beyond the rules above — declare only what you implement.

## 7. "No match" is an answer, not an error

This is load-bearing: it decides whether a provider is recorded as failing.

A provider that has looked and found nothing has **answered**. Both of the following are
correct, and this service treats them identically as a healthy empty result:

- a success response carrying an empty list:
  `{"id":N,"result":{"candidates":[]}}` (or `{"offers":[]}`, or `{"artwork":[]}`; `null` in
  place of `[]` is also accepted),
- an error response with code `not_found`:
  `{"id":N,"error":{"code":"not_found","message":"no such film in this catalogue"}}`.

How this service maps them:

| Wire answer | `Search` | `Availability` | `Artwork` | `Details` |
|---|---|---|---|---|
| empty list in `result` | empty slice, nil error | empty slice, nil error | empty slice, nil error | n/a |
| error `not_found` | empty slice, nil error | empty slice, nil error | empty slice, nil error | `nil` record, nil error |
| any other error code | error | error | error | error |
| transport failure / timeout | error | error | error | error |

`not_found` exists as a distinct code precisely so a provider can distinguish "I definitively
do not know this movie" from "I failed". Reporting a failure as a no-match silently poisons the
catalogue with missing data; reporting a no-match as a failure makes the fallback chain retry a
provider that already answered, and marks a working provider as unhealthy.

`Details` returning an empty record with no error is **not** a no-match. The reference host
converts a nil record with a nil error into `not_found`; over the wire, a provider must send the
`not_found` code itself.

## 8. Error codes

The complete set this implementation emits. A provider must use these codes; this service
preserves whatever string arrives, but only `not_found` and `unsupported` change its behaviour.

| Code | Meaning | Emitted when | Retryable |
|---|---|---|---|
| `invalid_request` | the request could not be parsed or validated | malformed JSON line (id echoed as 0), foreign or missing `protocol`, `params` that fail to decode (wrong JSON type, non-object body), a query/ref that identifies nothing, an empty request line | no — the request must be fixed |
| `unknown_method` | the method is not one of the six | any other `method` string | no |
| `protocol_violation` | the framing broke | line over 1 048 576 bytes, connection closed mid-line | no — the connection is then closed, because the framing cannot be trusted |
| `not_found` | a definitive "I do not know this movie" | a lookup that matched nothing | not an error; must not be retried |
| `unsupported` | a capability the manifest does not declare | a request for an undeclared capability; an implementation returning `provider.ErrUnsupported` | no — the capability will never become available |
| `internal` | a provider-side failure | an implementation error, a panic, a result that cannot be encoded | yes — this is the only "try again later" code |

Notes:

- Nothing in this package implements retry. The retryable column describes how a caller should
  read the code; `pkg/plugin` reports and stops.
- A code outside this set is passed through intact in `plugin.RemoteError.Code`. It is treated
  as an ordinary failure (`not_found` and `unsupported` are the only codes with special
  meaning), so do not invent a code and expect it to be understood.
- `unsupported` from the provider also satisfies `errors.Is(err, provider.ErrUnsupported)`, so
  a caller cannot tell a built-in refusal from an external one. That is intentional.
- A transport failure is not an error code. A timeout surfaces as
  `context.DeadlineExceeded`; a connect failure, a bad frame, or a wrong id surfaces as a Go
  error (a protocol violation satisfies `errors.Is(err, plugin.ErrProtocolViolation)`).

## 9. Versioning

- The protocol identifier is the literal string `llm-catalog.provider.v1`. It is versioned
  independently of the service and of the provider.
- It appears in **every request**, in the `protocol` field, and in the manifest's `protocol`
  field.
- There is no handshake and no negotiation. A peer that is sent an identifier it does not
  recognise must refuse the connection rather than guess.
- An unknown version in a request is rejected with `invalid_request` (reference message:
  `unsupported protocol "some-other.protocol.v9", expected "llm-catalog.provider.v1"`). The
  reference host performs this check before dispatching on method, so the code is
  `invalid_request` even for a known method.
- An unknown version in a manifest makes the manifest invalid, and the provider is never
  adopted.
- Responses carry no protocol field. Version checking is therefore one-directional: this
  service tells the provider which version it speaks; the provider's reply is checked only
  through its id, shape and the manifest.
- Adding a field is backward compatible in both directions (unknown fields are ignored);
  changing a field's meaning, renaming a method, or changing a code string is not.

## 10. Timeouts and failure attribution

| Property | Value |
|---|---|
| Default per-call budget | **15 seconds** (`plugin.DefaultTimeout`) |
| Configurable | yes, per client (`plugin.WithTimeout`); a non-positive value is refused at construction |
| Scope | one call = one socket, one request, one response. The budget covers connect, write, read and response decode |
| `describe` at construction | bounded by the same budget, using a background context |
| Enforcement | a context deadline, a socket read/write deadline derived from it, and a watcher that closes the connection when the context is cancelled so a blocked read unblocks immediately rather than at the deadline |
| Timeout error | `context.DeadlineExceeded` |
| Cancellation error | `context.Canceled` |
| Partial results | never returned. A call that times out returns nothing, not the bytes it read so far |

What a provider should assume:

- It has at most the client's budget to answer, and may have less if the operator configured a
  shorter timeout.
- The connection will be **closed** when the budget expires; the provider will see EOF. That is
  normal, not a fault, and must not crash it or leak a goroutine.
- Nothing is retried automatically within a call, so a provider that needs 20 seconds for a
  legitimate upstream fetch should return quickly with `internal` (retryable) rather than hold
  the connection past the deadline.
- A provider that is slow, unavailable, or dead is **blamed for its own delay**: the call fails,
  the failure is attributed to that provider, and the scan continues. A missing socket path
  makes the provider unconstructible; it does not panic and does not fabricate an identity.

## 11. Worked examples

Each line below is the exact wire bytes. Every line ends with a single `0x0A`.

### 11.1 `describe`

Request — note there is **no** `params` field:

```
{"protocol":"llm-catalog.provider.v1","id":1,"method":"describe"}
```

Response:

```
{"id":1,"result":{"id":"reference","name":"Reference Plugin","version":"1.0.0","kind":"metadata","capabilities":["search","details","availability","artwork"],"protocol":"llm-catalog.provider.v1"}}
```

### 11.2 `search`

Request:

```
{"protocol":"llm-catalog.provider.v1","id":2,"method":"search","params":{"query":{"title":"matrix"}}}
```

Response:

```
{"id":2,"result":{"candidates":[{"provider_id":"reference","provider_name":"Reference Plugin","title":"The Matrix","year":1999,"tmdb_id":603,"imdb_id":"tt0133093","overview":"A hacker learns the world he lives in is a simulation.","poster_url":"https://example.invalid/poster/603.jpg","score":1}]}}
```

### 11.3 `search` with no match — both forms are correct

Success with an empty list:

```
{"id":2,"result":{"candidates":[]}}
```

Or the explicit no-match:

```
{"id":2,"error":{"code":"not_found","message":"no candidates for that title"}}
```

### 11.4 `details` for an unknown film

Request:

```
{"protocol":"llm-catalog.provider.v1","id":4,"method":"details","params":{"ref":{"tmdb_id":999999}}}
```

Response — the code, not an empty object, is what makes this a healthy no-match:

```
{"id":4,"error":{"code":"not_found","message":"provider returned no record for the given ref"}}
```

### 11.5 `health`

Request:

```
{"protocol":"llm-catalog.provider.v1","id":3,"method":"health"}
```

Response:

```
{"id":3,"result":{"state":"healthy","reason":"in-memory reference plugin"}}
```

A provider that is temporarily unable to serve would answer, for example:

```
{"id":3,"result":{"state":"cooling_down","reason":"upstream returned 429","retry_after":"2026-12-03T10:15:00Z"}}
```

### 11.6 The two rejections

Unknown method:

```
{"protocol":"llm-catalog.provider.v1","id":21,"method":"definitely.not.a.method"}
```
```
{"id":21,"error":{"code":"unknown_method","message":"unknown method \"definitely.not.a.method\""}}
```

Foreign protocol version:

```
{"protocol":"some-other.protocol.v9","id":41,"method":"describe"}
```
```
{"id":41,"error":{"code":"invalid_request","message":"unsupported protocol \"some-other.protocol.v9\", expected \"llm-catalog.provider.v1\""}}
```

## 12. Conformance checklist

The suite is `plugin.Suite` in `pkg/plugin/conformance.go`. It is run against the provider's
socket:

```go
plugin.Suite{
    SocketPath: "/run/my-plugin.sock",
    Fixtures: plugin.Fixtures{
        SearchQuery:  provider.Query{Title: "matrix"},   // must match at least one film
        KnownRef:     provider.Ref{TMDBID: 603},         // must resolve through Details
        MissingRef:   provider.Ref{TMDBID: 999999},      // must produce not_found
        MissingQuery: provider.Query{Title: "no such film"}, // must produce no candidates, no error
    },
}.Run(t)
```

The four fixtures are required and are supplied by the provider's author: only they know a
title their catalogue resolves and a title it must refuse. A suite that guessed would either
pass a provider that knows nothing or fail a good provider with a different catalogue. A
missing fixture, a missing socket path and a missing transport all fail immediately — a skipped
conformance run would let an unusable provider look acceptable.

Each check runs as its own subtest, so a failure names the rule that broke.

A provider passes when all of the following hold.

**Manifest and identity**

1. It answers `describe` with a JSON object whose `id`, `name`, `version` and `kind` are all
   non-empty.
2. Its manifest `protocol` equals `llm-catalog.provider.v1`.
3. Every capability it declares is one of `search`, `details`, `availability`, `artwork`.
4. Its effective identity and capability list, as observed by this service, exactly mirror the
   manifest, including capability order.
5. It does not require this service to send a request for a capability it did not declare:
   the client refuses an undeclared capability with `provider.ErrUnsupported` before dialling,
   and the reference host answers such a request `unsupported` without calling the
   implementation. Declaring `chat` is rejected outright.

**Health**

6. `health` returns a `state` from the six known values.
7. When the state is not usable (`cooling_down`, `auth_failed`, `disabled`), `reason` is
   non-empty.

**Capability behaviour**

8. `search` with the fixture query returns at least one candidate.
9. Every returned candidate has a non-empty `title`; any candidate that sets `provider_id` sets
   it to the manifest `id`.
10. `search` with a query it cannot answer returns no candidates and **no error**.
11. `details` with the known ref returns a record whose `title` is non-empty, and whose
    `tmdb_id`, when set, equals the requested `tmdb_id`.
12. `details` with the missing ref returns the `not_found` code over the raw protocol, which
    this service maps to a nil record and a nil error.
13. When `availability` is declared, `availability` for the missing ref returns no offers and
    no error; likewise `artwork` returns no images and no error when `artwork` is declared.

**Protocol rejection — every error response must also carry a non-empty `message`**

14. An unknown method returns `unknown_method`.
15. `search` with `{"query":{"title":42}}` returns `invalid_request`.
16. `details` with a `params` body that is not an object (e.g. `"not-an-object"`) returns
    `invalid_request`.
17. `details` with an empty `ref` (`params: {"ref":{}}`) returns `invalid_request`.
18. A request line that is not valid JSON (e.g. truncated params) is answered with
    `invalid_request`; answering with id 0 is acceptable, because the id of an unparseable line
    is not trustworthy.
19. A request whose `protocol` is another string returns `invalid_request`.
20. A request line larger than 1 048 576 bytes is refused with `protocol_violation` or
    `invalid_request`, or the connection is closed — it is never answered with a result.
21. Every response echoes the request `id` unchanged.

**Operational requirements not asserted by the suite but relied on in service**

22. It serves one request per connection without requiring connection reuse, and serves several
    connections concurrently.
23. It answers within the caller's budget (15 s by default), returning `internal` rather than
    holding a connection past the deadline.
24. It does not need a socket created by this service, and removes a stale socket path before
    binding.

Four further checks in the suite — `ClientRejectsIDMismatch`, `ClientRejectsOversizedResponse`,
`ClientBoundsHungCall`, `ClientFailsOnAbsentSocket` — test **this service's client** against a
deliberately hostile host. A provider cannot fail them; they exist so that both halves of the
protocol are proven to fail safely.

## 13. Known gaps in this specification's enforcement

Stated plainly so no implementer is misled:

- A non-Go provider that declares a capability and then never serves it cannot be detected from
  the manifest. It fails a conformance check, not a registration check.
- The client never reuses a connection, so the "many requests per connection" behaviour of the
  reference host is exercised by nothing on the client side. A provider may close after one
  response.
- `"result": null` is accepted as a zero-value result rather than rejected, which makes "omit
  the result" a subtly wrong way to say "nothing found". Use `not_found`.
- Responses do not echo the protocol version, so a provider has no way to say "I speak a
  different version" other than by a request-level rejection it will never be able to send.
- Retryability of `internal` is documented, not implemented: nothing in `pkg/plugin` retries.
