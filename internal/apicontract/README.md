# apicontract

Keeps `api/openapi.yaml` and the running router from describing different APIs.

The contract is only worth generating clients from if something fails when it drifts. This
package is that something. It is developer-time tooling: nothing in the service imports it, and
it adds no runtime dependency (it uses `gopkg.in/yaml.v3`, which the service already depends on
for `config.yaml`).

## What the check does

Two inventories are extracted, then compared:

| Inventory | Source | How |
|---|---|---|
| Router | `cmd/api-gin/main.go` | `ParseRouterSource` reads the registration lines (`v1group.GET("/movies/:id", ...)`), resolves each receiver through its `router.Group("/api/v1")` chain, and rewrites `:id` into `{id}` |
| Contract | `api/openapi.yaml` | `ParseContract` reads `paths:` and each path item's operation members |

Both sides become `[]Route` (method + path template). `CompareRoutes` then reports every
difference, naming the offending route:

```
route is registered but missing from the contract: GET /api/v1/stats
route is in the contract but not registered: GET /api/v1/legacy
path parameter is named differently: GET /api/v1/covers/{movie_id} (router names [movie_id], contract names [cover_id])
```

Three properties are deliberate:

- **Matching is by path shape, not string equality.** Each parameter is erased before matching
  (`/api/v1/movies/{}`), so `:id` and `{id}` are the same route (the two spellings genuinely
  differ) while `{id}` and `{movieID}` are a reported rename rather than one missing route plus
  one extra route. Those are different defects.
- **It fails closed.** A Gin wildcard (`*path`), an unsupported registration (`Handle`, `Static`),
  a path item with no operation, or a member under `paths:` that is neither an operation nor a
  path-item field is an error, not a skip. A parser that quietly skipped what it could not read
  would report agreement while missing routes.
- **It is static and deterministic.** No server, no database, no network, no ordering surprises;
  the same inputs always produce the same list.

The SDK check is a separate, narrower one: `ExtractPathShapes` reads the URL literals in the
non-test files under `pkg/sdk` and requires each to correspond to a declared path (format verbs
become anonymous parameters, so `"/api/v1/movies/%d"` is compared as `/api/v1/movies/{}`). It
proves the client calls nothing the contract does not declare; it cannot prove a response body
matches, because that needs a live server.

## What it does not cover

- **Response shapes.** Route coverage is what the static check can prove. Validating real bodies
  against the schemas needs a running instance and is out of scope here.
- **Mutations and fixtures.** No endpoint is exercised, so no side effect is possible — and, by
  the same token, nothing here confirms a handler still populates its fields.
- **Status codes.** A handler that starts returning 409 without the contract being updated does
  not fail this check.
- **SDK test files.** They are skipped on purpose: a test may call a path that does not exist in
  order to assert how a 404 looks.

## Running it

```
export GOCACHE=/mnt/DATA7TB/llm_catalog/gocache TMPDIR=/mnt/DATA7TB/llm_catalog/tmp GOTMPDIR=/mnt/DATA7TB/llm_catalog/tmp
go test -race ./internal/apicontract/ -count=1 -v
```

The tests are the check; there is no separate binary. `go test ./...` and `make ci` run them
with everything else.

A quick look at the contract alone:

```
python3 -c "import yaml; d=yaml.safe_load(open('api/openapi.yaml')); print('paths:', len(d['paths']))"
```

## When the check fails

1. Read the message: it names the route and the kind of difference.
2. If the route is new, describe it in `api/openapi.yaml` — fields copied from the Go structs, not
   invented.
3. If the route is gone, remove its path from the contract. A contract describing a removed
   endpoint breaks every generated client, so this is not optional cleanup.
4. If a parameter was renamed, decide which name is right and make both sides agree; a generated
   client exposes that name to its callers.

Do not make the check pass by widening it. `Methods` and `pathItemKeys` list what is understood
on purpose — extending them is a decision about what the contract must describe, and should be
made deliberately.
