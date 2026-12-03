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

Priorities are configuration, not code. Reordering them changes selection order with no
source change.

## External providers (any language)

`pkg/plugin` defines a newline-delimited JSON protocol over a Unix socket:

```
→ {"protocol":"llm-catalog.provider.v1","id":1,"method":"search","params":{…}}
← {"id":1,"result":{…}}          or   {"id":1,"error":{"code":"…","message":"…"}}
```

Methods: `describe`, `health`, `search`, `details`, `availability`, `artwork`.

Why a Unix socket with JSON lines rather than gRPC or HTTP: it needs no dependencies, no
port arbitration and no TLS story on a single-tenant host, and it is implementable from
any language in a few dozen lines. A plugin author does not need this repository.

Safety properties, all enforced in code and covered by the conformance suite:

- A response whose `id` does not match the request, or a line over the 1 MiB cap, is a
  **protocol violation** with its own error type — never a silent success.
- Every call is bounded by a timeout, so a hanging plugin cannot stall a scan.
- A capability the manifest does not declare returns `ErrUnsupported` immediately.
- Results pass through the same acceptance rules as built-ins, so an external provider
  cannot inject data that a built-in would have been refused.

`plugin.ConformanceSuite` is reusable: it runs against the reference server and against a
real subprocess over a real socket, so "my plugin works" is a checkable claim.

## SDK

`pkg/sdk` wraps the public HTTP API with typed requests, responses and errors. It depends
only on the standard library and `pkg/provider` — no web framework, no internal packages.
It is simultaneously a client and the executable specification of the HTTP contract.

## Adding a provider

**In-tree:** implement the capability interfaces, register in `internal/providers/register.go`,
add a priority in configuration.

**Out-of-tree:** implement the protocol in any language, register the socket path in
configuration, run the conformance suite.

Neither path requires changing a caller, the enricher, or the fallback chain. That is the
test of whether this architecture works.
