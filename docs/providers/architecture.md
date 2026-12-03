# Provider architecture

How a caller asks for enrichment without knowing who performs it, and how a third party
can add an implementation without forking this repository.

## The layers, in dependency order

```
        callers (scanner, enricher, API handlers)
                        │
                        ▼
            pkg/provider  ── contracts + Registry        (no I/O, no vendors)
                        │
        ┌───────────────┼────────────────┐
        ▼               ▼                ▼
 internal/providers   pkg/plugin      pkg/sdk
 (built-in wiring)   (external impls)  (HTTP client)
        │               │
        ▼               ▼
 internal/metadata   any language
 (concrete clients)  (over a socket)
```

The rule that makes the abstraction real: **a caller may import `pkg/provider` and
`pkg/sdk`. A caller may never import a concrete provider package.** If a caller names a
vendor, the abstraction has failed and the change is rejected.

## Contracts

A provider declares an `Identity`, the `Capabilities` it can perform, and its `Health`.
Each capability is backed by an interface:

| Capability | Interface | Method |
|---|---|---|
| `search` | `Searcher` | `Search(ctx, Query) ([]Candidate, error)` |
| `details` | `Detailer` | `Details(ctx, Ref) (*Record, error)` |
| `availability` | `AvailabilityReporter` | `Availability(ctx, Ref) ([]Availability, error)` |
| `artwork` | `ArtworkLister` | `Artwork(ctx, Ref) ([]Artwork, error)` |
| `chat` | `Chatter` | `Chat(ctx, prompt) (string, error)` |

Declaring a capability you do not implement is a **registration error**, not a runtime
surprise: `Implements()` is checked at `Register()` time, alongside empty ids and
duplicate ids. A provider that lies about what it can do would otherwise fail deep inside
a scan, where the failure is expensive to diagnose.

## Registry

`provider.Registry` holds registrations and answers questions about them.

- `ByCapability(c)` returns **enabled** providers ordered by `priority` ascending, then
  `id` ascending. The tie-break by id exists so the same configuration always produces
  the same call sequence — the fallback chain depends on determinism.
- `SetEnabled` / `SetPriority` persist through a `Store` **before** mutating memory. If the
  store rejects the write, memory is left untouched, so the running configuration can
  never disagree with what a restart will produce.
- `Load` applies persisted overrides and ignores ids that no longer exist — a provider
  removed from the build must not prevent startup.

`Enabled` and `Health` are deliberately separate facts:

> A provider that is disabled **and** has rejected credentials reports both. Neither
> conceals the other.

This is what makes Simkl legible: `enabled: false` (operator switch) plus
`health.state: auth_failed` with a reason naming `client_id_failed` and the setting to fix.

## Built-in providers

`internal/providers` adapts the concrete clients in `internal/metadata` to the contracts.
Adapters map types and nothing else: no business logic, no retry policy, no fallback
decisions. Those belong to the enricher and the registry.

| id | kind | capabilities | notes |
|---|---|---|---|
| `tmdb` | metadata | search, details, artwork | primary identification source |
| `omdb` | metadata | search, details | second rung; no-match is healthy |
| `trakt` | availability | availability | streaming offers |
| `watchmode` | availability | availability | streaming offers |
| `simkl` | availability | availability | **disabled by default** — see `simkl.md` |
| `fanart` | artwork | artwork | logos, clearart, disc art |
| `llm` | llm | chat | last resort, strictly sequential |

Priorities are constants in `internal/providers/register.go` (`tmdb` 10, `omdb` 20, `trakt` 30, `watchmode` 40, `simkl` 50, `fanart` 60, `llm` 100) because `internal/config` carries no priority list — it is not a second source of truth. An operator changes the order through `Registry.SetPriority`, which persists the override in `provider_settings` and applies it at the next start. Reordering them changes selection order with no source change.

## External providers (any language)

`pkg/plugin` defines a newline-delimited JSON protocol over a Unix socket:

```
→ {"protocol":"llm-catalog.provider.v1","id":1,"method":"search","params":{…}}
← {"id":1,"result":{…}}          or   {"id":1,"error":{"code":"…","message":"…"}}
```

Methods: `describe`, `health`, `search`, `details`, `availability`, `artwork`.

The envelope, every field of every payload, the framing limit, the error codes and the
timeout expectation are specified normatively in
[`plugin-protocol.md`](plugin-protocol.md) — that document, not this summary, is what a
third-party provider is implemented against.

Why a Unix socket with JSON lines rather than gRPC or HTTP: it needs no dependencies, no
port arbitration and no TLS story on a single-tenant host, and it is implementable from
any language in a few dozen lines. A plugin author does not need this repository.

Safety properties, each enforced in code and covered by the conformance suite:

- A response whose `id` does not match the request, or a line over `MaxLineBytes`
  (1 MiB), is a **protocol violation** with its own error type — never a silent success.
- Every call is bounded by a timeout (`DefaultTimeout` 15 s, or `WithTimeout`), so a
  hanging plugin cannot stall a scan.
- A capability the manifest does not declare returns `provider.ErrUnsupported`
  immediately, and a manifest that fails validation (empty id, foreign protocol version)
  is refused before the provider is adopted.

`plugin.Suite` is reusable: it runs against the reference server, against a real Go subprocess,
and against the Python provider in `examples/providers/python/`, all over real sockets, so
"my plugin works" is a checkable claim.

### Runtime loading

`internal/providerruntime.RegisterExternal` is what turns a configured socket into a
provider the registry can select. It is called from the tail of
`RegisterDefaults`, so external providers are registered **after** the built-ins — which
means the duplicate-id check already covering built-ins also covers them, and its error
names the built-in as the registered party and the external provider as the incoming one.

The optional configuration section:

```yaml
external_providers:
  - id: python-reference        # registry key, API id, and the key for persisted overrides
    socket: /run/user/1000/llm-catalog-python.sock
    priority: 70                # 0 means unset → DefaultExternalPriority (70)
    enabled: true               # absent means enabled
```

`internal/config` validates the shape only — an entry with no `id`, an entry with no
`socket`, or two entries claiming one `id` is refused at load, naming the entries. It never
dials or stats a socket, because a provider being down is a runtime condition this service
reports, not a reason to refuse to start. The `priority: 0` → 70 rule is applied twice, in
validation and again in `effectivePriority` at load, so a `Config` built in code cannot
register a provider at priority 0 and silently pre-empt every built-in.

For each entry, loading:

1. dials the socket and fetches the manifest with `describe`, bounded by
   `DefaultExternalTimeout` (5 s) — a peer that accepts and never answers fails here
   instead of hanging startup;
2. validates the manifest: non-empty `id`, a protocol version this build speaks, a known
   capability vocabulary, and — beyond what `plugin.NewClient` already checks — that every
   declared capability has a v1 method behind it (`provider.Implements`). A capability
   declared but not carried by the protocol would otherwise pass validation and then fail
   on every call;
3. refuses a manifest whose `id` differs from the configured `id`, because the configured
   id is what the provider list and the persisted enable/priority overrides are keyed by,
   and one provider must not be known by two names;
4. registers it with `source = "external"`, the configured (or defaulted) priority, and the
   configured enabled flag as the **starting** state — the subsequent `Registry.Load`
   applies the operator's persisted overrides on top, which is how a provider disabled
   through the API stays disabled across a restart.

Registering a wrong manifest is a load failure, not a startup failure. Only a duplicate id
is returned as an error, because two providers claiming one identity is the one condition
no ordering can resolve honestly. Cancellation is honoured between providers, so a shutdown
arriving mid-load stops the pass rather than dialling the remaining sockets.

### A provider that cannot be loaded becomes an unusable entry

An unreachable socket, a manifest that never arrives, or an invalid manifest does not fail
the call and does not remove the provider from the list. A `unusableProvider` stand-in is
registered instead, carrying the configured `id`, `source: "external"`, the load failure as
its health reason, and an **empty capability set**.

Each of those choices is deliberate:

- Skipping the entry would make a mistyped socket path invisible: the operator would see a
  provider list without the provider they just configured and would have nothing to act on.
- The empty capability set is the honest answer, not a shortcut — the manifest never
  arrived, so nothing is known about what the provider can do. It also means no capability
  selection can route real work to a provider that is not there.
- `Identity().Name` falls back to the configured id and `Kind` is left empty, because both
  came from the manifest. Echoing the operator's own key is truthful; inventing a display
  name or guessing the kind would put a wrong label on an entry someone is trying to
  diagnose.
- `Health()` reports the same reason that was logged, every time it is asked, worded for a
  human. Callers display it verbatim and never invent one.

The result is that startup succeeds, the built-ins are unaffected, and
`GET /api/v1/providers` lists the broken entry with the socket and the failure in its
health reason.

### Health vocabulary

`pkg/provider` owns the states, and there is exactly one definition of them:

| State | Meaning |
|---|---|
| `unknown` | not observed yet |
| `healthy` | answering |
| `degraded` | answering but failing often |
| `cooling_down` | deliberately not being called right now |
| `auth_failed` | credentials rejected |
| `disabled` | an operator switched it off |
| `unavailable` | registered but cannot be used: never answered, or answered with something invalid |

`unavailable` is deliberately **not** `disabled`. Collapsing the two produces
`enabled: true, state: disabled` for an external provider whose socket was never reachable
— an entry that reads as though someone switched it off when in fact nothing has ever
reached it, and when the fault is ours to fix rather than the operator's to toggle.

`provider.AllHealthStates()` and `provider.HealthState.Valid()` are the only entries into
that vocabulary. They exist because the list used to be repeated inline in three places —
`pkg/plugin/client.go`, `pkg/plugin/conformance.go` and `cmd/catalog/plugin.go` — and three
copies of a moving list drift, with the drift symptom being a provider rejected for a state
the service itself invented.

### Authoring

Two commands, neither of which reads `config.yaml` or the database:

```bash
catalog plugin scaffold ./my-provider --language go   # or --language python
catalog plugin verify --socket /run/user/1000/llm-catalog-python.sock
```

`scaffold` writes a provider that answers `describe`, `health` and one capability and
passes `verify` with no edits — a skeleton full of `TODO`s would teach the wrong shape and
violate this project's no-placeholder rule. `verify` speaks the protocol directly, because
it is about the provider's side of the wire: a raw exchange is the only way to observe an
id echo, an accepted oversized line, or the exact error code an unknown method produced. It
runs ten named rules, prints one PASS/FAIL line per rule, and exits non-zero if any fails.

Its fixture flags (a title it can find, a ref it can resolve, a ref it must not resolve, a
query that returns nothing) default to the scaffolded sample catalogue. A provider serving
different records has to supply them; only its author knows a title it can find. The Python
example does exactly that.

### What is not yet true

An external provider is loaded, listed with `source: "external"`, ordered by priority, and
reachable through `catalog providers probe <id>`. It is **not** called during a scan: the
enricher's stages are still hard-coded in `internal/metadata`, which does not import
`pkg/provider`, so no `Registry.ByCapability` result reaches enrichment. Consequently
plugin results are also not gated by `acceptMovie`. Both are tracked as open items in
`MASTER_TODO.md`.

## SDK

`pkg/sdk` wraps the public HTTP API with typed requests, responses and errors. Its
implementation imports only the standard library — no web framework, no internal packages.
(`pkg/provider` is on its import allowlist but nothing imports it today.)
Its test suite (`sdk_test.go`) pins the wire contract per endpoint: method, path, query,
body, headers, and the decoded value, against servers that emit the handlers' JSON. The
live-service check is `cmd/smoketest`, which is not part of `make ci`.

## Wiring status

Both binaries build the same registry, and it is the registry that decides whether a
provider may be called:

- `cmd/api-gin` registers the seven built-ins through
  `providerruntime.RegisterDefaults`, calls `Load`, then serves the three provider
  endpoints — so the list is populated, including providers registered disabled.
- `cmd/catalog` builds the registry for a scan and for `catalog providers` (list /
  enable / disable / re-prioritise), and installs
  `enricher.SetProviderEnabled(providerruntime.EnabledFunc(registry))`. The gate is read
  immediately before every provider call, so an operator decision applies to the next
  movie with no restart.
- Enablement crosses over; **order does not**. The enricher's stage order and the
  additive merge order remain written into the code rather than read from
  `Registry.ByCapability`. This is also why a registered external provider is not called by
  a scan yet.
- Both binaries load `external_providers` through `RegisterDefaults`, so a configured
  out-of-tree provider is registered, listed with `source: "external"` and probeable with
  `catalog providers probe <id>`. Wiring it into the scan's enrichment stages is the
  remaining work.

## Adding a provider

**In-tree:** implement the capability interfaces, register in `internal/providers/register.go`,
and pick a priority there (the constants are the source of truth; operators override them
per provider through `provider_settings`).

**Out-of-tree:** implement the protocol in any language (start from
`catalog plugin scaffold`), hold it to `catalog plugin verify --socket <path>`, then list it
under `external_providers` in `config.yaml`. Both binaries load that list at startup. Until
the registry is consulted by the enrichment stages, an external provider is listed, ordered
and probeable but not yet called by a scan.

Adding a provider in either form does not change a caller: the enricher asks about an id,
not a vendor. That is the test of whether this architecture works.
