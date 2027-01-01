# jmap-sorter

**English** | [简体中文](./README.zh-CN.md)

A minimal, zero-dependency Go utility that connects to Stalwart over **JMAP** and automatically **moves** messages from the **`Archive` root** into whitelisted multi-level **`Archive/<subfolder>`** mailboxes — with a built-in responsive Web rule manager.

## Security & Privacy Guarantees

- **Archive root only**: `Email/query` and `Email/queryChanges` strictly filter `inMailbox: archiveID` (non-recursive per RFC 8620 §5.5), and `Email/get` results are double-checked locally before matching. `INBOX`, `Sent`, `Drafts`, `Junk`, `Trash`, and existing subfolders are never scanned.
- **Zero body fetching**: `Email/get` is hardcoded to request only `["from", "to", "subject", "mailboxIds"]`. Bodies, HTML, and attachments are never read. History entries and rule-suggestion previews automatically mask detected verification codes/OTPs in `subject` (`***`) and truncate to ≤120 characters; subjects are never written to `slog` logs (toggle persistence via `HISTORY_INCLUDE_SUBJECT`).
- **Move only**: `Email/set` updates only `mailboxIds/<archiveID>: null` and `mailboxIds/<targetID>: true`. It never modifies `keywords` (e.g. `$seen`) and never calls `destroy`.
- **Target whitelist**: Rules must target `Archive` itself or `Archive/<subfolder>` (multi-level supported, e.g. `Archive/Finance/Bills`), blocking traversal and invalid segments. Optional `ALLOWED_TARGETS` adds a strict deployment-side allowlist.
- **Minimal attack surface**: Zero third-party Go dependencies, `CGO_ENABLED=0` static binary, `FROM scratch` container running as UID `65532`, hardened `compose.yaml` (`read_only`, `cap_drop: ALL`, `no-new-privileges`).
- **Web authentication & encrypted secrets**: Uses a 4-step **Web Onboarding Wizard** (`/onboarding`) — no environment variables are required to start the Web UI. On first startup, high-entropy random admin credentials are generated, prefilled in Step 1 (editable), and persisted only as a salted `PBKDF2-SHA256` hash in `/data/auth.json` (`0600`). Your Stalwart API Key is encrypted at rest (`AES-256-GCM` via `/data/master.key`, `0600`) inside `/data/config.json`. Uses a dedicated `/login` form with `HttpOnly` + `SameSite=Strict` session cookies (no HTTP Basic Auth popup), strict CSP, same-origin CSRF checks, and login failure rate limiting.

## Features

- **Grouped, nested rule engine (v2)**:
  - **Fields**: `from`, `to`, and `subject` (empty fields never match, including negated rules).
  - **Address match modes** (auto-sorted by precision): `exact`, `exact_with_subaddress` (auto-strips `+tag` per RFC 5233), `domain`, `subdomain` (`*.`), and `domain_and_subdomains` *(default)*.
  - **Subject match modes** (case-insensitive, auto-sorted by precision): `subject_exact`, `subject_prefix`, `subject_suffix`, `subject_contains`.
  - **Grouping, drag-and-drop, nesting & `skip`**: Top-level rules group by target folder (including `Archive` itself, or `跳过（继续匹配）` for `action: "skip"` filter parents). Groups are evaluated in user drag-and-drop order (newly created subfolder groups default above their parent); within a group or nested level, rules sort deterministically by `from → to → subject`, precision, pattern length descending, and non-negated first. Supports up to **4 levels** of nesting and `negate` on child rules (depth ≥ 2). Existing v1 `rules.json` upgrades automatically (backing up `rules.v1.bak.json`).
- **Rule Suggestions**:
  - Sample a scoped `Archive` path (in-memory TTL session, never persisted, `1,000 / 5,000 / all` cap), view the top 3 deduplicated candidates (keeping highest-precision mode when match sets are identical), cycle through more (3 at a time), expand OTP-masked `From / To / Subject` previews, edit and re-preview live, drill down up to 4 nested levels (no duplicate address fields; `subject` may repeat using common-prefix extraction), and save directly as a production rule.
- **Large Archive efficiency**:
  - Steady-state incremental scanning via `Email/queryChanges` (`O(new archived emails)`).
  - Full scans stream in batches using JMAP `#ids` result references, single-batch `Email/set` updates, `anchor` pagination (with `anchorNotFound` fallback), and an end-of-scan `queryChanges(sinceQueryState: startQueryState)` catch-up pass so even older emails archived mid-scan are never missed.
  - Real-time push via JMAP `EventSource` (SSE, RFC 8620 §7.3) with debounce and automatic fallback to periodic polling.
  - Rule edits immediately cancel any active scan and restart a clean full scan of the `Archive` root with the latest `rulesRevision`.
  - **Reorganize sorted subfolders** (`mode: "reorganize"`): explicitly re-evaluate already-sorted emails inside `Archive` and its subfolders (or a specific subtree such as `Archive/Bank`, e.g. splitting `Archive/Bank` into `Archive/Bank/HSBC` and `Archive/Bank/CMB`). Emails already in their target folder are skipped, unmatched emails stay in place, and non-`Archive` folders are strictly rejected. Available in the Web UI (with Dry-run preview) and via CLI (`--once --reorganize --reorganize-scope Archive/Bank`).
  - Automatic batch sizing: when `BATCH_SIZE` is unset, uses the server's advertised `min(maxObjectsInGet, maxObjectsInSet)` (falling back to `200`). When explicitly set below the server limit, the Web UI displays an optimization tip.
- **Dry-run preview**: Supported via `--dry-run` CLI flag, `DRY_RUN=true`, and Web UI preview buttons. Never creates folders, moves messages, or advances scan state.
- **Embedded Web UI**:
  - **4-step Web Onboarding Wizard** (`/onboarding`) and **System Settings** (`/settings`): configure admin username/password, auto-discover JMAP session from your Stalwart base URL, run non-destructive API Key permission verification, and pick which account's `Archive` to manage (with an `INBOX` visibility check to verify ACL isolation).
  - **Monitor Start/Stop & Safety Locks**: explicit Start/Stop button for SSE + polling, empty-rules protection (disallows starting monitoring or scanning when no enabled rules exist), and rule-edit locking while monitoring is running.
  - **Writable-folder dropdown & in-UI "Create & Share Subfolder"**: Rule targets are selected strictly from verified writable folders (`mayAddItems == true`). Under a shared `Archive` setup, you can create & share new multi-level subfolders directly in the Web UI using a temporary primary-account API key **held strictly in browser page memory** (never persisted, cleared on page refresh).
  - **Compact accordion Web UI**: The Rules panel defaults to collapsed and auto-collapses when monitoring starts. Target groups and nested groups act as accordions (one expanded at a time), drag-and-drop reorders groups, expanded parent rules show condition → children → fallback footer in execution order, and status polling never resets collapse state.
  - Responsive light/dark interface with zero external CDNs, browser local timezone timestamps, live scan progress, rule CRUD/toggle/nesting, manual triggers, and OTP-masked classification history (no bodies).

## Quick Start (Docker Compose)

**No `.env` file or JMAP environment variables are required** when using the Web Onboarding Wizard (`.env` is optional in `compose.yaml`).

1. Prepare the data directory and start the container directly:
   ```bash
   mkdir -p data
   docker compose up -d
   ```
   > By default `compose.yaml` pulls `ghcr.io/sw68uk/jmap-sorter:latest` (updated on `v*` release tags). Use `:main` for the latest `main` build, or uncomment `build:` to build locally. *(If running behind an HTTPS reverse proxy, optionally copy `.env.example` to `.env` and set `COOKIE_SECURE=true`.)*

2. Open `http://127.0.0.1:8080` — you will be guided through the 4-step `/onboarding` wizard (keep port `8080` bound to localhost/LAN only):
   - **Step 1**: Review or edit the prefilled random admin username & password.
   - **Step 2**: Enter your Stalwart Base URL (auto-discovers `/.well-known/jmap`).
   - **Step 3**: Paste your Stalwart API Key — permissions are verified automatically (blocks advancing if required permissions are missing).
   - **Step 4**: Pick the target account whose `Archive` you want to sort (including shared accounts).

3. Add and enable at least one rule, then click **Start Monitoring & Polling**! You can adjust any setting or update your admin username/password anytime under **Settings** (`/settings`).

> To isolate `jmap-sorter` strictly to **`Archive`** at the server level (so `INBOX` is completely inaccessible), see the **[Stalwart Least-Privilege & Archive Isolation Guide](./docs/stalwart-token.md)**.

## CLI Usage

```bash
# Single dry-run preview against a local data directory
JMAP_SESSION_URL=https://mail.example.com/.well-known/jmap \
JMAP_BEARER_TOKEN=... \
./jmap-sorter --data-dir ./data --once --dry-run
```

## Configuration

All variables below are **optional** when using the Web Onboarding Wizard and Settings UI (`/settings`). `JMAP_*` environment variables are only needed for headless pre-seeding on first boot or CLI `--once` mode.

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `JMAP_SESSION_URL` | CLI / Headless only | - | JMAP session URL (e.g. `https://mail.example.com/.well-known/jmap`) |
| `JMAP_BEARER_TOKEN` | CLI / Headless only | - | Bearer token (takes precedence over App Password) |
| `JMAP_USERNAME` | CLI / Headless only | - | JMAP username (paired with `JMAP_APP_PASSWORD`) |
| `JMAP_APP_PASSWORD` | CLI / Headless only | - | Dedicated App Password |
| `JMAP_ACCOUNT_ID` | No | Auto / UI | Override `primaryAccounts["urn:ietf:params:jmap:mail"]` |
| `LISTEN_ADDR` | No | `:8080` | Web UI listener address |
| `COOKIE_SECURE` | No | `false` | Force `Secure` cookie flag (enable behind HTTPS proxy) |
| `DATA_DIR` | No | `/data` | Directory for `auth.json`, `rules.json`, `state.json`, `history.json` |
| `SCAN_INTERVAL` | No | `5m` | Periodic fallback polling interval |
| `JMAP_EVENTSOURCE` | No | `true` | Enable JMAP SSE real-time listener |
| `EVENTSOURCE_DEBOUNCE` | No | `3s` | Debounce window after SSE state changes |
| `BATCH_SIZE` | No | Auto (`200`) | Leave unset to use server `min(maxObjectsInGet, maxObjectsInSet)` |
| `BATCH_PAUSE_MS` | No | `50` | Pause between full-scan batches (`0` disables) |
| `ALLOWED_TARGETS` | No | Empty | Optional comma-separated whitelist of relative `Archive/` subfolders |
| `HISTORY_LIMIT` | No | `200` | Max recent classification entries stored in `history.json` |
| `HISTORY_INCLUDE_SUBJECT` | No | `true` | Save OTP-masked, truncated (≤120 chars) `subject` in `history.json` (`0600`) |
| `DRY_RUN` | No | `false` | Run globally in read-only preview mode |

## Development & CI/CD

```bash
go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" ./cmd/jmap-sorter
```

- **CI** (`.github/workflows/ci.yml`): read-only token, runs `go vet`, `go test -race`, and `CGO_ENABLED=0` static build.
- **Dependabot** (`.github/dependabot.yml`): weekly updates for `github-actions`, `gomod`, and `docker` targeting `main`, grouped as `*-minor-patch`.
- **Dependabot Auto-Merge** (`.github/workflows/dependabot-auto-merge.yml`): uses `pull_request` (never `pull_request_target`) to squash auto-merge semver minor/patch and `*-minor-patch` group PRs.
- **Docker Build & Push** (`.github/workflows/docker.yml`): builds multi-arch `linux/amd64,linux/arm64` images to GHCR (`:main` on `main`, `:latest` + semver on `v*` tags). On `main`, waits for CI `success` and GitHub CodeQL (`dynamic/github-code-scanning/codeql`) `success`, and blocks publishing if any open `high` or `critical` CodeQL alert exists on `main`.
  > Note: Enable CodeQL default setup under GitHub **Settings → Code security** so the `main` Docker workflow gate can verify analysis results.

## AI Usage Disclosure

Parts of this project's architecture, Go implementation, embedded Web UI, tests, and bilingual documentation were developed with the assistance of AI coding tools, reviewed, tested, and verified for security and correctness before publishing.

## License

Licensed under the [MIT License](./LICENSE).
