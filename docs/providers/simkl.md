# Simkl provider — status, deferral, and local boot

**Status: registered, disabled by default, deferred to a later stage.**
Full integration against the live Simkl service is not claimed and is not being claimed
until an operator supplies a real Simkl application key.

## Why it is deferred

The integration code is complete: it resolves a TMDB id to a Simkl id through
`GET /redirect`, then fetches `GET /movies/{id}?extended=full`. It is not unverified
code — it is exercised by tests against a local fixture (see below).

What blocks it is a **credential**, not a code path. The live service answers:

```json
{"error":"client_id_failed","message":"Your client_id is wrong"}
```

The configured `simkl.client_id` is byte-identical to the configured Trakt client id.
Simkl and Trakt issue unrelated application keys; one cannot stand in for the other.

This is deliberately documented rather than hidden, because the honest failure is
contained and cheap:

- Simkl is registered **disabled by default** in the provider registry, and the enricher
  consults that registry before each provider call, so a default scan never calls it.
- Once an operator enables it, `provider_state` is the second gate: a rejected credential
  parks Simkl in `auth_failed` for 24 hours after one call, so it costs nothing per scan
  and cannot corrupt catalogue data.
- The error text names `client_id_failed` and the setting to fix, and it is produced on
  the *redirect* call — the first call made — rather than a bare `simkl status 412`
  discovered later. (That was a real defect: the actionable message existed only on the
  movie-fetch path, which a rejected credential never reaches.)

## What the operator must do for live use

1. Create an application at <https://simkl.com/settings/developer/>.
2. Copy its **client id** (and secret, if the app uses one).
3. Set them in the ignored config file — never in a tracked file:

   ```yaml
   simkl:
     client_id: <your Simkl app client id>
     client_secret: <your Simkl app client secret>
     base_url: https://api.simkl.com
     timeout_seconds: 15
     rate_limit_per_second: 1
   ```

4. Enable the provider (see *Enabling* below) and confirm it reports `healthy`.

Nothing in the codebase needs to change for this.

## Local boot — exercising Simkl today

The catalog ships a local fixture for exactly this situation:
`tools/simklfixture` (handlers) and `cmd/devsimkl` (process).

It serves the two endpoints the client calls:

| Request | Response |
|---|---|
| `GET /redirect?to=simkl&tmdb=<id>&type=movie&client_id=…` | `301` with `Location: https://simkl.com/movies/<simklID>/<slug>` (the client reads the id from the path; it never follows the redirect) |
| `GET /movies/<simklID>?client_id=…&extended=full` | `200` with a synthetic movie record |
| `GET /healthz` | `200 {"status":"ok"}` |

A missing or literally invalid `client_id` is rejected with `401` and
`{"error":"client_id_failed"}`, mirroring the live failure so the handling can be tested.

> **The records are synthetic and say so in their `overview` text.** The fixture is a
> development aid. It is not a Simkl emulator, it does not contain real metadata, and a
> production configuration must never point at it.

### Option A — Docker

```bash
docker compose -f docker-compose.dev.yml --profile simkl-fixture up -d
docker compose -f docker-compose.dev.yml --profile simkl-fixture ps    # wait for healthy
```

### Option B — directly

```bash
go run ./cmd/devsimkl -addr 127.0.0.1:19920
```

### Point the catalog at it

Use a **separate** config for local work so the production `config.yaml` keeps pointing at
the real service:

```yaml
simkl:
  client_id: local-fixture
  client_secret: local-fixture
  base_url: http://127.0.0.1:19920
  timeout_seconds: 5
  rate_limit_per_second: 100
```

Then enable the provider:

```bash
curl -X PATCH http://127.0.0.1:8080/api/v1/providers/simkl \
     -H 'Content-Type: application/json' \
     -d '{"enabled":true}'
```

`GET /api/v1/providers/simkl` then reports `enabled: true`. Its `health.state` is what the
provider itself reports, so against the fixture you should see `healthy` after the first
successful call; against the live service you will see `auth_failed` until a real Simkl app
key is configured.

Both binaries build the same registry and the enricher consults it before each provider
call, so the next `./catalog-scan rescan` respects this switch without a restart. If you
have not started the server, `./catalog-scan providers disable simkl` writes the same
setting to `provider_settings`.

> **Verified path today.** The fixture is proven by
> `internal/metadata/simkl_fixture_test.go`, which drives the real `SimklClient` against
> `tools/simklfixture` over `httptest`. The HTTP procedure above is the operator-facing
> path; no live success against `api.simkl.com` is claimed.

### Tear down

```bash
docker compose -f docker-compose.dev.yml --profile simkl-fixture down
# and re-disable the provider so the next scan does not call a stopped fixture
curl -X PATCH http://127.0.0.1:8080/api/v1/providers/simkl \
     -H 'Content-Type: application/json' -d '{"enabled":false}'
```

## How this is verified without the live service

`internal/metadata/simkl_fixture_test.go` drives the **real** `SimklClient` — the same
resolve-then-fetch code used in production — against the fixture:

- a known TMDB id resolves through the redirect and fetches a record;
- an unknown id is a **healthy no-match** (`nil, nil`), not a provider failure;
- a rejected credential returns an error naming `client_id_failed` and `simkl.client_id`.

That is the difference between "the code exists" and "the code is known to work".

## What is not claimed

- No live success against `api.simkl.com` is claimed or implied.
- Simkl does not currently contribute data to the catalogue.
- The fixture's data is synthetic and must never be used to populate a real library.
