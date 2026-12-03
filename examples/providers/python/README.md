# Python reference provider

A catalogue provider written in Python, using the standard library only, that speaks the
out-of-process provider protocol (`llm-catalog.provider.v1`) over a Unix socket.

Every other provider in this repository is Go. This one exists to make the reason the socket
protocol was chosen a demonstrated fact rather than a claim: **a provider can be written in
another language, by someone who never opens the Go packages.** CI starts this process and
holds it to the same `pkg/plugin` conformance suite the Go reference host must pass.

Nothing here is a placeholder and nothing is skipped. If `python3` is missing the test fails
with an explanation instead of passing quietly, because a skip would be evidence of nothing.

## Requirements

- Python 3.8 or newer (developed and exercised on 3.14). **Standard library only** — there is
  nothing to `pip install`, so CI cannot break because a package index was unreachable.
- No Go needed to run the provider. Go is needed only to run the conformance suite and the
  catalogue.

## Run it

```sh
python3 examples/providers/python/provider.py /run/user/$(id -u)/llm-catalog-python.sock
```

The only argument is the Unix socket path to create and serve on. The process:

- replaces a stale socket file at that path (and refuses to touch the path if it holds a
  regular file — that would be deleting data nobody asked it to delete);
- prints one `ready <path>` line on stdout once it is listening;
- serves until `SIGINT` or `SIGTERM`, then closes its listener, its open connections, and
  unlinks the socket.

`ready` is printed for supervisors, but it is not proof of readiness: a socket that is bound
is not the same as a process that is answering. Poll `health` over the protocol for that, which
is exactly what `conformance_test.go` does.

## What it implements

| Method | Behaviour |
|---|---|
| `describe` | The manifest: `id` `python-reference`, name, version `1.0.0`, kind `metadata`, capabilities `["search","details"]`, protocol `llm-catalog.provider.v1`. The protocol string is stated explicitly rather than relying on the Go host's default. |
| `health` | A fixed `healthy` with a reason. There is no upstream for it to be sick about. |
| `search` | Matches the synthetic catalogue by `tmdb_id`, by `imdb_id`, or by title (exact, prefix, then substring), with the year excluding a contradictory entry. No match is an empty `candidates` list — a healthy answer, not an error. |
| `details` | Resolves one catalogue entry by id or by exact title (plus year when given) and returns the full record. An unknown entry is `not_found` with a message naming what was looked up. |
| `availability`, `artwork` | Not declared in the manifest, so an asking caller gets `unsupported` — a protocol error, not an empty result. The capability gate is exercised rather than assumed. Adding either is one line in `CAPABILITIES` and a handler in `_dispatch`. |
| anything else | `unknown_method`. Never a crash, never a silent empty result. |

Framing matches the Go host exactly: newline-delimited JSON, one request answered by exactly
one response on the same connection, the request `id` echoed unchanged, a 1 MiB cap on a single
line **including its terminating newline**, an over-cap line refused with
`protocol_violation` (the connection is then closed, because the frame can no longer be
trusted), and a line that does not parse answered with `id` `0` and `invalid_request`.

## Verify it

### What CI runs

```sh
go test -race ./examples/providers/python/ -count=1 -v
```

`conformance_test.go` starts `provider.py` as a real subprocess on a real socket in
`t.TempDir()`, polls `health` until the provider answers, then runs `plugin.Suite` with this
provider's fixtures. Every check is a subtest, so a failure names the rule that broke:

```
ManifestIsValid  ClientMirrorsManifest  HealthIsActionable  SearchFindsCandidates
DetailsResolvesKnownRef  NotFoundIsHealthy  RejectsUnknownMethod  RejectsMalformedParams
RejectsForeignProtocol  RejectsOversizedLine  ClientRejectsIDMismatch
ClientRejectsOversizedResponse  ClientBoundsHungCall  ClientFailsOnAbsentSocket
```

It also asserts, before the suite, that the search result carries `provider_id`
`python-reference` and a title beginning `Synthetic ` — proof that the answers really came from
this Python process and that the records are still openly synthetic fixtures.

### Against a provider you started yourself

```sh
python3 examples/providers/python/provider.py /tmp/py-provider.sock &
go run ./cmd/catalog plugin verify --socket /tmp/py-provider.sock \
  --query "Synthetic Feature Alpha" \
  --known-tmdb 900001 \
  --missing-tmdb 900999 \
  --missing-query "no such synthetic film"
```

The fixture flags are required in spirit: only the provider's author knows a title it can find
and a title it must refuse. These four values are the ones in `pythonFixtures()`.

`plugin verify` ships with this release; a binary that predates the `plugin` subcommand prints
the top-level usage instead of running the suite. In that case use the Go test above, which
drives the identical suite against the same process.

## Register it with the catalogue

`external_providers` is optional; leaving it out changes nothing for an existing deployment.
The `id` in configuration must equal the `id` this provider declares in its manifest, because
the service registers a provider under one name only.

```yaml
external_providers:
  - id: python-reference
    socket: /run/user/1000/llm-catalog-python.sock
    priority: 100     # lower runs first; unset falls back to the service's default
    enabled: true     # absent means enabled
```

After a restart, `GET /api/v1/providers` lists it with `source: "external"` and its manifest
capabilities, and it participates in enrichment by priority like any built-in. A missing or
dead socket leaves startup successful and the provider listed as unusable with a reason.

**Do not register this provider for real enrichment.** It serves three invented films and it
will contribute nothing. It is evidence that the protocol is language independent; it is not a
data source.

## This is a fixture, and it must stay obviously so

- Titles are `Synthetic Feature Alpha`, `Beta`, `Gamma` — the conformance test fails if a
  candidate title stops starting with `Synthetic `.
- Ids are `900001`–`900003`, outside every real TMDB id range in use here.
- Every URL uses the reserved `.invalid` TLD, so no client can fetch one by accident.

## Implementation notes from the Python side

Feedback for `docs/providers/plugin-protocol.md`, gathered while writing this provider from
the protocol code and the conformance suite. Each of these is somewhere the document (or the
suite) left an implementer guessing.

1. **The line cap includes the terminator, and the suite cannot distinguish `cap` from
   `cap+small`.** `pkg/plugin` documents `MaxLineBytes` as inclusive of the newline while the
   conformance check sends `MaxLineBytes+64`. An implementation that counts only payload bytes
   — off by one — passes. Probing at exactly `cap` (must be accepted) and `cap+1` (must be
   refused) would pin the boundary; as written, the document has to carry that precision
   alone.
2. **A framing violation may be answered *or* the connection may simply be closed.** The
   suite accepts a bare close (`checkRejectsOversizedLine` returns on a transport error), so
   "answer with `protocol_violation` and close" is folklore rather than a checked rule. This
   provider answers *and* drains the peer's remaining bytes before closing, so the answer is
   actually readable — a detail no test required and the document does not mention.
3. **`id: 0` for an unparseable line is not exercised.** `server.go` documents it and this
   provider implements it, but the suite's truncated-JSON case only asserts the error code, so
   an implementation that echoes a guessed id still passes.
4. **Capability-before-params ordering is only checkable for declared capabilities.**
   The Go host reports `unsupported` before it looks at params. A Python provider that
   validated params first would pass every suite check (the only undeclared capabilities it
   probes are `availability`/`artwork`, called with a well-formed ref), yet behave differently
   from the reference host. Either the document states the ordering as normative, or the suite
   needs a case for it.
5. **The `availability` and `artwork` payload shapes are never validated from a foreign
   process.** `Fixtures` has anchors only for search and details, and
   `NotFoundIsHealthy` touches the other two only when a manifest declares them. A provider
   author in another language therefore gets no test signal for `AvailabilityResult` /
   `ArtworkResult` and must read the DTO field names out of `protocol.go`. Fixtures for those
   two capabilities, or an explicit statement that they are uncovered, would close the gap.
6. **`omitempty` is a wire fact, not a Go detail.** Numeric fields are omitted when zero, so a
   peer must treat "absent" and "zero" as the same thing (`year: 0` means "no year given").
   That is true across the whole envelope and worth one line in the document.
