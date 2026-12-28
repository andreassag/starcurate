# starcurate

`starcurate` automatically organizes your starred GitHub repositories into your own **GitHub Star Lists**. It fetches newly starred repos (with a short README excerpt), classifies them in the background using **Gemini** or **Mistral** Batch APIs, tags archived or inactive projects, and saves summaries and metadata for future reference.

## What It Does

- **Fetches newly starred repos**: Picks up repositories you haven't classified yet, including metadata and a bounded README excerpt for better context.
- **Classifies asynchronously**: Sends repositories to your chosen LLM provider's Batch API (**Gemini** or **Mistral**) so jobs run cheaply in the background instead of blocking on every star.
- **Syncs to GitHub Star Lists**: Creates any missing Star Lists for you and assigns each repository to **1–3** of your configured lists (replacing any previous list memberships on that repo).
- **Flags archived and stale repos**: Automatically adds a separate lifecycle list (default: `Archived / Stale`) alongside a repo's regular lists if it is archived or hasn't been updated in `STALE_AFTER_DAYS` (default: 2 years). Repositories are **never** unstarred.
- **Saves metadata**: Stores classified lists, short tags, one-sentence summaries, and staleness info in a JSON file locally or in S3-compatible object storage.

## How It Works

Because batch jobs can take time to finish, scheduled runs are split into two short requests so the service can scale down between checks:

1. **`POST /submit`** (or `POST /` with `{"action":"submit"}`): Finds unclassified starred repositories (skipping already-classified and currently in-flight repos), chunks them into batches of up to 50 repos, and submits up to your configured `LLM_CONCURRENT_BATCH_REQUESTS` and `LLM_BATCH_ENQUEUED_TOKENS` limits. Each submitted job is saved immediately so partial progress is never lost.
2. **`POST /collect`** (or `POST /` with `{"action":"collect"}`): Polls all active batch jobs. Pending jobs stay queued; failed jobs are cleared; finished jobs are validated, applied to your GitHub Star Lists, and saved to state.

`GET /healthz` is an unauthenticated health check returning `{"status":"ok","provider":"<gemini|mistral>"}`.

All `POST` endpoints require `TRIGGER_AUTH_TOKEN` (via `Authorization: Bearer <token>` or `X-Trigger-Token`) unless you explicitly set `ALLOW_UNAUTHENTICATED=true`.

## Prerequisites

- **GitHub token**: A **classic Personal Access Token** with the **`user`** scope (required by GitHub to create and update Star Lists).
- **LLM API key**: A Gemini or Mistral API key.
- **Storage**: A local file path (for the backfill CLI) or an S3-compatible bucket (for scheduled server deployment).

## Quick Start: Organize Existing Stars

Use the `starcurate-backfill` CLI on your machine to classify repositories you have already starred.

1. **Choose a provider and build**:

   You pick your batch provider (`gemini` or `mistral`) at build time:

   ```bash
   make build PROVIDER=gemini
   # or
   make build PROVIDER=mistral
   ```

2. **Configure `.env`**:

   ```bash
   cp .env.example .env
   ```

   Set `GITHUB_TOKEN`, `LLM_API_KEY`, your storage settings, and your custom list definitions (see [docs/classification-guideline.md](docs/classification-guideline.md)).

3. **Preview and run**:

   ```bash
   # Preview on 5 repos without changing GitHub Lists or saved state
   ./bin/starcurate-backfill-gemini --env-file .env --submit --wait --dry-run --limit 5

   # Classify a batch and wait for results (repeat until status=no_new_repos)
   ./bin/starcurate-backfill-gemini --env-file .env --submit --wait

   # Inspect saved state
   ./bin/starcurate-backfill-gemini --env-file .env --inspect-state
   ```

   Other useful flags: `--collect` (poll an already submitted job), `--poll-interval` (default `30s`), and `--reclassify` (ignore saved state and re-run classification on all stars).

## Scheduled Deployment (Server Mode)

To keep new stars organized automatically, run `starcurate` on any container platform that can serve HTTP and accept scheduled `POST` requests (it is packaged as a small static image suited for low-memory serverless containers):

1. Build and push the image for your provider:

   ```bash
   docker build --build-arg LLM_PROVIDER=gemini -t <registry>/starcurate:gemini .
   ```

2. Create an S3-compatible bucket (for example, Scaleway Object Storage) and access keys to store `state.json`.
3. Deploy the container (port `8080`, scales to zero; e.g. 70 mvCPU / 128 MB RAM) with the environment variables from `.env.example`.
4. Set up two scheduled `POST` triggers with `Authorization: Bearer <TRIGGER_AUTH_TOKEN>`:
   - `POST /submit` — e.g. weekly (`0 2 * * 0`)
   - `POST /collect` — e.g. every 4 hours (`0 */4 * * *`)

## Customizing Your Lists

`starcurate` uses whatever Star Lists you configure—see [docs/classification-guideline.md](docs/classification-guideline.md) for how to define and customize your lists, add descriptions to guide classification, configure stale-repo handling, and reclassify later.

## Configuration

Provider API URLs (`https://generativelanguage.googleapis.com` for Gemini, `https://api.mistral.ai` for Mistral), the GitHub API URL (`https://api.github.com`), batch size (`50` repos/batch), inline payload limit (`16 MiB`), README fetch concurrency (`2`), and README excerpt limit (`6144` bytes) are built in so you only need to configure the essentials below.

### GitHub

| Variable | Default | Description |
| --- | --- | --- |
| `GITHUB_TOKEN` | *(required)* | Classic PAT with the `user` scope |
| `GITHUB_LISTS_PRIVATE` | `false` | Optional: create missing Star Lists as private |

### LLM Provider

| Variable | Default | Description |
| --- | --- | --- |
| `LLM_API_KEY` | *(required)* | API key for the compiled provider |
| `LLM_MODEL` | `gemini-2.5-flash` / `mistral-small-latest` | Optional: model identifier override |
| `LLM_CONCURRENT_BATCH_REQUESTS` | `5` | Maximum number of active in-flight batch jobs |
| `LLM_BATCH_ENQUEUED_TOKENS` | `3000000` | Maximum estimated input tokens enqueued across active jobs (`0` = unlimited) |

### Classification Lists

| Variable | Default | Description |
| --- | --- | --- |
| `ALLOWED_LISTS_JSON` | *(required if `ALLOWED_LISTS` unset)* | JSON array of `{"name","description"}` objects (or strings) |
| `ALLOWED_LISTS` | *(required if JSON unset)* | Comma-separated list of target Star List names |
| `STALE_LIST_NAME` | `Archived / Stale` | Lifecycle list name (set empty to disable) |
| `STALE_AFTER_DAYS` | `730` | Days since last push before flagging as stale |

### State Storage

| Variable | Default | Description |
| --- | --- | --- |
| `STATE_BACKEND` | `s3` (server) / `file` (CLI) | Storage backend (`s3` or `file`) |
| `STATE_FILE` | — | Path to state JSON file when `STATE_BACKEND=file` |
| `S3_ENDPOINT` / `S3_REGION` | — / `fr-par` | S3-compatible endpoint URL and region |
| `S3_BUCKET` / `S3_KEY` | — / `starcurate/state.json` | Bucket name and object key |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | — | S3 credentials |
| `S3_PATH_STYLE` | `true` | Use path-style S3 addressing |

### Server & Security

| Variable | Default | Description |
| --- | --- | --- |
| `PORT` | `8080` | HTTP listen port |
| `TRIGGER_AUTH_TOKEN` | *(required unless allowed)* | Shared secret for `Authorization: Bearer` or `X-Trigger-Token` |
| `ALLOW_UNAUTHENTICATED` | `false` | Allow unauthenticated `POST` requests |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |

## Development

```bash
make fmt
make lint
make test-all-providers
make coverage PROVIDER=gemini
make docker-build PROVIDER=gemini
```

Additional resource and container-limit checks are available via `make bench-resources` and `make docker-test-limits`.

## License

Apache License 2.0 — see [LICENSE](LICENSE).
