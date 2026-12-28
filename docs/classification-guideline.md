# Customizing Your Classification Lists

`starcurate` does not use a fixed set of categories. You define your own GitHub Star Lists, and the classifier assigns each repository to **1 to 3** of them (plus an optional lifecycle list for archived or inactive projects).

## Defining Your Lists

You can define your lists in either JSON (recommended) or comma-separated format. If both are set, `ALLOWED_LISTS_JSON` takes precedence.

### Option 1: `ALLOWED_LISTS_JSON` (Recommended)

Use an array of `name` and `description` objects. Descriptions are passed directly to the LLM and are the easiest way to steer how edge cases are sorted.

```bash
ALLOWED_LISTS_JSON='[
  {"name": "Developer Tools", "description": "CLIs, editors, linters, formatters, testing, and build tooling."},
  {"name": "AI & Machine Learning", "description": "Models, inference engines, agent tooling, and ML frameworks."},
  {"name": "Infrastructure", "description": "Containers, orchestration, deployment, networking, and self-hosting."},
  {"name": "Libraries & Frameworks", "description": "Reusable SDKs, packages, and application frameworks."}
]'
```

You can also pass a plain JSON array of strings (`["Developer Tools", "AI & Machine Learning"]`) if descriptions are not needed.

### Option 2: `ALLOWED_LISTS`

For a quick setup with list names only, use a comma-separated list:

```bash
ALLOWED_LISTS="Developer Tools,AI & Machine Learning,Infrastructure,Libraries & Frameworks"
```

> **Limit:** GitHub allows up to **32 Star Lists** per account. Your configured lists plus the stale/archived list (if enabled) must stay within this limit.

## Tips for Designing Good Lists

- **Match how you actually browse your stars.** Broad, distinct themes work better than dozens of narrow buckets. A set of roughly 6–15 lists is usually easy to scan and accurate to classify.
- **Clarify boundaries in descriptions.** If two lists overlap, briefly explain what belongs in each one so the model doesn't guess.
- **Keep descriptions concise.** Every classification request includes your list definitions, so short, direct descriptions keep prompts fast and inexpensive.
- **Avoid catch-all lists when possible.** Too many repos tend to gravitate toward vague names like `Tools` or `Other` unless you spell out what goes there.

## Multi-List Assignment & Metadata

- Each repository is assigned **1 to 3** of your configured lists—never zero, and never a list you didn't define.
- Cross-cutting projects can live in multiple lists at once (for example, an AI coding CLI in both `AI & Machine Learning` and `Developer Tools`, or a deployment CLI in `Developer Tools` and `Infrastructure`).
- Along with list memberships, `starcurate` saves **2–5 short tags** and a **one-sentence summary** for each repository in your state file.

## Archived & Stale Repositories

Lifecycle tracking is handled automatically outside of the LLM, so do **not** add the stale list to `ALLOWED_LISTS_JSON` or `ALLOWED_LISTS`.

- **`STALE_LIST_NAME`** (default: `Archived / Stale`): Added alongside a repository's regular lists whenever it is archived on GitHub or has had no pushes within `STALE_AFTER_DAYS` (default: `730` days).
- Set `STALE_LIST_NAME=` (empty) to disable this list.
- Repositories are **never** automatically unstarred.

## Updating Your Lists Later

Already-classified repositories are skipped on normal runs. If you add, rename, or rewrite your lists and want existing stars updated to match:

1. Update `ALLOWED_LISTS_JSON` or `ALLOWED_LISTS` in your `.env` (and in your deployed server config, if applicable).
2. Preview the changes with the backfill CLI:

   ```bash
   ./bin/starcurate-backfill-gemini --env-file .env --submit --wait --dry-run --limit 5 --reclassify
   ```

3. Run with `--reclassify` (without `--dry-run`) to re-process your stars. Note that updating a repository replaces its existing Star List memberships with the new assignments.
