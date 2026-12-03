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

Not yet true: "plugin results pass through the same acceptance rules as built-ins". Those
rules live in `internal/metadata` and nothing there consumes a `pkg/provider` provider yet,
so an external provider cannot be installed at all, let alone have its results gated.

`plugin.ConformanceSuite` is reusable: it runs against the reference server and against a
real subprocess over a real socket, so "my plugin works" is a checkable claim.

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
  `Registry.ByCapability`.
- No process reads a plugin socket path from configuration, so an out-of-tree provider
  cannot be installed yet. `pkg/plugin` is a tested library without a caller.

## Adding a provider

**In-tree:** implement the capability interfaces, register in `internal/providers/register.go`,
and pick a priority there (the constants are the source of truth; operators override them
per provider through `provider_settings`).

**Out-of-tree:** implement the protocol in any language, run the conformance suite against
your process. Installing it still needs the configuration loader that does not exist yet;
until then it is a library-level capability, not an operator-facing one.

Adding a provider in either form does not change a caller: the enricher asks about an id,
not a vendor. That is the test of whether this architecture works.
