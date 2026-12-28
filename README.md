# starcurate

`starcurate` is a zero-dependency, pure-stdlib **Go 1.26** tool that fetches newly starred GitHub repositories (metadata + bounded README), classifies them asynchronously via an LLM **Batch API** (compile-time selectable between **Gemini** and **Mistral**), flags archived/stale repositories, persists structured metadata to **S3-compatible Object Storage**, and syncs memberships directly into **GitHub Star Lists** (strict-replace mode, dual-tagging `Archived / Stale`).

It is packaged as a minimal `FROM scratch` container (`CGO_ENABLED=0`, `GOMEMLIMIT=96MiB`, root CA certificates, non-root UID `65532`) tuned for **70 mvCPU / 128 MB RAM** serverless containers.

## Architecture

Because LLM batch jobs have up to a 24-hour SLA, work is split into two fast HTTP CRON ticks so the container scales to zero in seconds:

- **`POST /submit`** (or `POST /` with `{"action":"submit"}`):
  1. Loads `state.json` (with ETag) from S3. If an `active_job` lock exists, exits `200 OK` immediately (idempotency guard against duplicate batch submissions).
  2. Fetches newly starred repositories newest-first via GitHub GraphQL (stopping at already-classified repos), reading READMEs with a bounded `io.LimitReader` (`README_MAX_BYTES`, default `6144`).
  3. Submits an inline batch job honoring `LLM_RPM`, `LLM_TPM`, `LLM_RPD`, `LLM_MAX_BATCH_SIZE`, and `LLM_MAX_PAYLOAD_BYTES`.
  4. Saves `active_job` + updated quota back to S3 using `If-Match`.
- **`POST /collect`** (or `POST /` with `{"action":"collect"}`):
  1. Loads `state.json` from S3. If idle, exits `200 OK`.
  2. Polls batch status. If still pending/running, exits `200 OK` immediately.
  3. Once succeeded, fetches results, auto-creates any missing GitHub Star Lists, validates JSON output against `ALLOWED_LISTS`, deterministically dual-tags `Archived / Stale`, applies `updateUserListsForItem` (strict-replace), clears `active_job`, and saves `state.json`.
- **`GET /healthz`**: Unauthenticated health endpoint returning `{"status":"ok","provider":"<gemini|mistral>"}`.

All `POST` routes are **fail-closed**: `TRIGGER_AUTH_TOKEN` is required (`Authorization: Bearer <token>` or `X-Trigger-Token`, constant-time compared) unless `ALLOW_UNAUTHENTICATED=true`.

## Compile-Time Provider Modules

To keep container images minimal and free of unused SDK/adapter code, batch providers are selected strictly at compile time using Go build tags:

```bash
# Gemini native inline Batch API (v1beta)
make build PROVIDER=gemini
make docker-build PROVIDER=gemini

# Mistral native inline Batch API (v1)
make build PROVIDER=mistral
make docker-build PROVIDER=mistral
```

Building without `-tags gemini` or `-tags mistral` (or with both) fails at compile time.

## First-Pass Local Backfill

Use the separate `starcurate-backfill` CLI on your workstation to classify all existing starred repositories without bloating the serverless container image:

```bash
cp .env.example .env
# Edit .env with GITHUB_TOKEN (classic PAT with `user` scope), LLM_API_KEY, and S3 or file backend.

# Safe dry run on 5 repos
./bin/starcurate-backfill-gemini --env-file .env --submit --wait --dry-run --limit 5

# Full pass (repeat --submit --wait until status=no_new_repos, respecting LLM_MAX_BATCH_SIZE)
./bin/starcurate-backfill-gemini --env-file .env --submit --wait

# Inspect persisted state
./bin/starcurate-backfill-gemini --env-file .env --inspect-state
```

## Deploying (Platform-Agnostic & Scaleway Example)

Any container runtime capable of running a stateless HTTP image with injected environment variables and two scheduled `POST` triggers works:

1. Build & push `docker build --build-arg LLM_PROVIDER=gemini -t <registry>/starcurate:gemini .`
2. Create an S3-compatible bucket (e.g. Scaleway Object Storage in `fr-par`) and access keys.
3. Deploy the container (`min_scale=0`, `70 mvCPU`, `128 MB RAM`, port `8080`) with env vars/secrets from `.env.example`.
4. Wire two CRON triggers with `Authorization: Bearer <TRIGGER_AUTH_TOKEN>`:
   - `POST /submit` — e.g. weekly (`0 2 * * 0`)
   - `POST /collect` — e.g. every 4 hours (`0 */4 * * *`)

## GitHub Token Scope

GitHub's Star Lists GraphQL mutations (`createUserList` and `updateUserListsForItem`) require a **classic Personal Access Token** with the **`user`** scope.

## Classification Guideline

See [docs/classification-guideline.md](docs/classification-guideline.md) for the unbiased 12-list + `Archived / Stale` taxonomy.

## Environment Variables

| Variable | Default | Description |
| --- | --- | --- |
| `GITHUB_TOKEN` | *(required)* | Classic PAT with `user` scope |
| `GITHUB_API_URL` | `https://api.github.com` | GitHub API base URL |
| `GITHUB_LISTS_PRIVATE` | `false` | Create missing Star Lists as private |
| `FETCH_CONCURRENCY` | `2` | Max concurrent fallback README fetches (`1..8`) |
| `README_MAX_BYTES` | `6144` | Bounded README truncation limit (`1024..32768`) |
| `LLM_API_KEY` | *(required)* | Provider API key |
| `LLM_BASE_URL` | provider default | Override API base URL |
| `LLM_MODEL` | `gemini-2.5-flash` / `mistral-small-latest` | Model identifier |
| `LLM_RPM` / `LLM_TPM` / `LLM_RPD` | `15` / `250000` / `1000` | Peak request/token/day limits |
| `LLM_MAX_BATCH_SIZE` | `50` | Max repos per batch job |
| `LLM_MAX_PAYLOAD_BYTES` | `16777216` | Max inline JSON payload bytes (16 MiB) |
| `ALLOWED_LISTS` / `ALLOWED_LISTS_JSON` | *(required)* | Ground-truth thematic list names (and optional descriptions) |
| `STALE_LIST_NAME` | `Archived / Stale` | Lifecycle list name (empty disables list dual-tag) |
| `STALE_AFTER_DAYS` | `730` | Days since last push before flagging stale |
| `STATE_BACKEND` | `s3` (server) / `file` (CLI) | State store backend |
| `STATE_FILE` | — | Path to JSON state file when `STATE_BACKEND=file` |
| `S3_ENDPOINT` / `S3_REGION` / `S3_BUCKET` / `S3_KEY` | `—` / `fr-par` / `—` / `starcurate/state.json` | S3-compatible store location |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` / `S3_PATH_STYLE` | `—` / `—` / `true` | S3 credentials and addressing mode |
| `PORT` | `8080` | HTTP listen port |
| `TRIGGER_AUTH_TOKEN` | *(required unless allowed)* | Shared bearer / `X-Trigger-Token` secret |
| `ALLOW_UNAUTHENTICATED` | `false` | Permit unauthenticated `POST` routes |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Development & Resource Verification

```bash
make fmt
make lint
make test-all-providers
make coverage PROVIDER=gemini
make bench-resources PROVIDER=gemini
make bench-resources PROVIDER=mistral
make docker-test-limits PROVIDER=gemini
```

## License

Apache License 2.0 — see [LICENSE](LICENSE).
