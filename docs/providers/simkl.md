# Simkl provider — status, deferral, and the local instance

**Integration status: registered, disabled by default, deferred to a later stage.**
**Local instance status: implemented, built, running on demand.**

Full integration against the live Simkl service is not claimed and is not being claimed until
an operator supplies a real Simkl application key. What *is* delivered is a running local
instance of the Simkl contract, so the deferred code path can be executed, configured and
debugged today instead of rotting untested.

## Why the integration is deferred

The client code is complete: it resolves a TMDB id to a Simkl id through `GET /redirect`,
then fetches `GET /movies/{id}?extended=full`. What blocks it is a **credential**:

```json
{"error":"client_id_failed","message":"Your client_id is wrong"}
```

The configured `simkl.client_id` is byte-identical to the configured Trakt client id. Simkl
and Trakt issue unrelated application keys; one cannot stand in for the other.

This is contained and cheap: Simkl is registered disabled, so it is never called during a
scan; enabling it without a valid key costs one rejection and a cooldown.

## The local instance

`submodules/simkl-service` is a git submodule containing a standalone Simkl-compatible HTTP
service. It is a real service with its own repository, tests, dataset, Makefile and
Dockerfile — not a test fixture bolted onto this one.

Why a submodule: it is independently versioned and independently useful, it can be cloned
and run without this repository, and its history does not belong in this one. It follows the
same convention as `submodules/constitution`.

### Obtain, build, run

```bash
git submodule update --init submodules/simkl-service

cd submodules/simkl-service
make build
./bin/simkl-service -addr 127.0.0.1:19920 -data data/movies.json
```

It serves:

| Request | Response |
|---|---|
| `GET /healthz` | `200 {"status":"ok","service":"simkl-service","records":N}` |
| `GET /redirect?to=simkl&tmdb=<id>&type=movie&client_id=…` | `301` with `Location: https://simkl.com/movies/<simklID>/<slug>`; `404` unknown; `400` bad parameters |
| `GET /movies/<simklID>?client_id=…&extended=full` | `200` movie record; `[]` for an unknown id |
| anything else | explicit `404` — never a plausible fabrication |

Records are synthetic and self-identifying (`"fixture": true` plus an `overview` that says
so), so nothing it produces can be mistaken for real metadata once it lands in a database.

### Configure the catalogue to use it

Keep this separate from production, which points at `https://api.simkl.com`. The config path
is selectable with `CATALOG_CONFIG`, so running against the local instance never means editing
the production file and remembering to edit it back:

```bash
# config.simkl-local.yaml
simkl:
  client_id: local-instance
  client_secret: local-instance
  base_url: http://127.0.0.1:19920
  timeout_seconds: 5
  rate_limit_per_second: 100
```

```bash
export CATALOG_CONFIG=/path/to/config.simkl-local.yaml

./bin/catalog providers enable simkl      # switching on also clears any stale cooldown
./bin/catalog providers probe simkl --tmdb 550
```

`providers probe` is the check that matters: it isolates one provider and one call, so a
broken base URL, a rejected credential, and an honest "no records" are three distinguishable
outcomes instead of one silent skip in a scan log.

Expected output against a running instance:

```
provider  simkl (Simkl v2, source=builtin)
enabled   true
health    healthy
result    no offers (a healthy no-match, not a failure)
```

"No offers" is correct: Simkl's movie record carries metadata but no streaming offers, and
this build does not call the offers surface. The adapter reports zero offers rather than
inventing them, while still performing the lookup so a credential rejection surfaces as a
failure rather than hiding behind an empty list.

### Stop it

```bash
pkill -f simkl-service            # or Ctrl-C in the foreground
./bin/catalog providers disable simkl
```

## The in-repo test double

`tools/simklfixture` (handlers) and `cmd/devsimkl` (process) remain, for a different job:
fast, hermetic unit tests. `internal/metadata/simkl_fixture_test.go` drives the **real**
`SimklClient` against it, so the client's resolve-then-fetch logic and its error
classification are covered on every `go test` without needing a running service.

| | `tools/simklfixture` | `submodules/simkl-service` |
|---|---|---|
| Purpose | unit-test double | runnable instance |
| Started by | `httptest` in-process | its own process, its own port |
| Configuration | none | flags, dataset file, credential checking |
| Used by | `go test ./internal/metadata` | operators, live debugging, probes |

## What is verified, and what is not

Verified:
- The real client resolves and fetches against the running instance — the service's request
  log shows `GET /redirect?…tmdb=<id>` immediately followed by `GET /movies/<simklID>`.
- `providers probe simkl` returns the instance's answer, and a healthy no-match is reported
  as such rather than as a failure.
- The fixture-backed tests pass on every run (`go test ./internal/metadata`).

Not verified, and not claimed:
- No request has been made to `api.simkl.com` with a valid key, so live behaviour is unproven.
- Simkl does not currently contribute data to the catalogue, by design (see "no offers" above).
- The dataset allows a probe, but a full-scan integration call was not directly observed:
  the scanner does not re-enumerate a single file whose `scan_state` row is removed
  (`rescan` reported no visit to that path). That is a scanner behaviour to investigate on
  its own; it is recorded here rather than papered over.
