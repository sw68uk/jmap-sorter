# Stalwart Least-Privilege Configuration & Archive Isolation Guide

**English** | [简体中文](./stalwart-token.zh-CN.md)

A restricted API Key attached directly to your primary mail account **cannot stop a compromised token from accessing `INBOX`** in Stalwart, because Stalwart's `jmap*` API Key permissions are method-level rather than folder-level.

To make **`INBOX`, `Sent`, `Drafts`, `Junk`, and `Trash` genuinely inaccessible at the server level**, use **Option A (Recommended)**: a dedicated empty service account that only receives shared-mailbox ACL access to `Archive`.

---

## Option A (Recommended): Dedicated Service Account + `Archive`-Only Sharing

Stalwart natively supports **JMAP Mail Sharing (`urn:ietf:params:jmap:mail:share`)** and **IMAP ACL (RFC 4314)** using the same underlying per-mailbox rights.

### Architecture
```text
Your primary account (alice@example.com)
  ├── INBOX       (NOT shared — invisible to jmap-sorter)
  ├── Sent        (NOT shared)
  ├── Drafts      (NOT shared)
  ├── Junk        (NOT shared)
  ├── Trash       (NOT shared)
  └── Archive     ── shared via ACL / shareWith ──▶  jmap-sorter@example.com (empty account)
        └── ...                                         └── API Key (Replace mode + IP/expiry limits)
```

### Step 1: Create a dedicated empty service account and lock down its permissions
Create a low-privilege account in Stalwart (**Management → Directory → Accounts**), e.g. `jmap-sorter@example.com`:
- Keep its own mailbox empty (no real mail, no aliases).
- Do **not** add it to any admin or group account, and do **not** grant `impersonate` or any `sys*` permissions.
- Set the **account's own** `permissions` mode to **`Replace`** (or assign a dedicated minimal custom Role), keeping **only** the permissions below:

  ```json
  {
    "permissions": {
      "@type": "Replace",
      "permissions": {
        "authenticate": true,
        "jmapMailboxGet": true,
        "jmapEmailQuery": true,
        "jmapEmailQueryChanges": true,
        "jmapEmailGet": true,
        "jmapEmailUpdate": true
      }
    }
  }
  ```

  - **`authenticate` is required** so the account can sign in over JMAP at all.
  - **`jmapMailboxCreate` is NOT needed** when using the built-in **"Create & Share Subfolder"** panel in the Web UI (and is omitted above so the service account cannot create unshared ghost subfolders).
  - Omit `jmapEmailUpdate` as well if you only use `DRY_RUN=true`.
  - If your Stalwart release exposes separate session / EventSource permissions in `Replace` mode, include only those as needed.
  - Everything else (`imapAuthenticate`, `pop3*`, `emailSend`, `smtp*`, `sieve*`, `dav*`, `jmapEmailCreate`, `jmapEmailDestroy`, `jmapEmailSubmission*`, `jmapMailboxUpdate`, `jmapMailboxDestroy`, `jmapBlob*`, `jmapIdentity*`, `jmapSieveScript*`, `impersonate`, `sys*`) stays **denied** at the account level.

  > **Alternative (`Merge` mode)**: If your Stalwart version makes `Replace` on the account tricky to discover, temporarily use **`Merge`** and explicitly add `imapAuthenticate`, `emailSend` (plus `pop3*`, `sieve*`, `dav*`, `jmapEmailDestroy`, etc.) to `disabledPermissions` — then tighten to `Replace` once verified. Note that an API Key can **never** escalate beyond the permissions held by `jmap-sorter@example.com`.

### Step 2: Share **only `Archive`** (and existing subfolders if needed)
From `alice@example.com`, share **only `Archive`** with `jmap-sorter@example.com` (via a JMAP Sharing client or an IMAP ACL client).

> **Important**: Never share `INBOX`, `Sent`, `Drafts`, `Junk`, or `Trash`.

Grant only the minimum per-mailbox rights:

| JMAP `MailboxRights` | IMAP ACL (RFC 4314) | Needed? | Reason |
| --- | --- | --- | --- |
| `mayReadItems` | `l` + `r` | **Yes** | Look up `Archive` and read message metadata (`from`, `to`, `subject`, `mailboxIds`) |
| `mayAddItems` | `i` | **Yes** | Add matched messages into target `Archive/<subfolder>` |
| `mayRemoveItems` | `t` / `e` | **Yes** | Remove matched messages from source folder to complete MOVE |
| `mayCreateChild` | `k` | No (optional) | Not needed when creating & sharing subfolders from the Web UI (`POST /api/mailboxes/create-shared`) |
| `maySetSeen` | `s` | **No** | Do not allow altering read/unread flags |
| `maySetKeywords` | `w` | **No** | Do not allow altering stars/tags |
| `mayDelete` / `mayRename` | `x` | **No** | Do not allow deleting or renaming `Archive` itself |
| `mayAdmin` | `a` | **No** | Do not allow changing ACLs |
| `maySubmit` | — | **No** | Do not allow sending mail as `alice@example.com` |

> **Important subfolder behavior in Stalwart**: New child mailboxes created by `jmap-sorter` under a shared `Archive` do **not** automatically inherit `shareWith` rights from `Archive` (leading to `You are not allowed to add messages to mailbox ...`). For this reason:
> 1. Leave **`jmapMailboxCreate` (`mayCreateChild`) OFF** on `jmap-sorter@example.com`.
> 2. Use the built-in **"Create & Share Subfolder"** panel in the `jmap-sorter` Web UI (providing your primary account's temporary API Key **held only in browser memory** and cleared on refresh), which creates multi-level subfolders under `Archive` and grants `mayReadItems + mayAddItems + mayRemoveItems` cleanly.
> 3. The Web UI rule editor restricts selection strictly to verified writable folders (`mayAddItems == true`).

### Step 3: Create an API Key on `jmap-sorter@example.com`
Do **not** create the API Key on `alice@example.com`. Create it on **`jmap-sorter@example.com`**:

1. Because **Step 1 already locked `jmap-sorter@example.com` itself down with `Replace`**, you can simply set the API Key's permission mode to **`Inherit`** — it inherits that exact minimal set and avoids maintaining the same whitelist in two places.
   - Use **`Replace`** on the API Key **only if** you want this specific key to be **even narrower** than the account (for example, issuing a read-only preview key without `jmapEmailUpdate`, or omitting `jmapMailboxCreate` after pre-creating folders).
2. Set **`allowedIps`** (host running `jmap-sorter`) and **`expiresAt`** (e.g., 90–180 days).

> Note: An API Key can never escalate beyond its parent account's permissions, so `Replace` on the account (Step 1) + `Inherit` on the API Key gives the exact same security floor with less duplication.

### Step 4: Select the shared account in the Web Onboarding Wizard (no `.env` needed)
When using the Web UI, you do **not** need to configure any `.env` file or look up `accountId` via `curl`:
1. Start `jmap-sorter` and open `http://127.0.0.1:8080` to enter `/onboarding`.
2. In **Step 3**, paste your API Key and click **Verify Permissions** — `jmap-sorter` automatically probes every accessible account and shows **`INBOX` hidden (`未暴露 INBOX`)** vs **`INBOX` visible** alongside `Archive` detection.
3. In **Step 4**, pick `alice@example.com`'s shared account and click **Finish Setup** (your API Key is stored encrypted with `AES-256-GCM` in `/data/config.json`).

*(Optional)* If you prefer headless `.env` pre-seeding or CLI `--once` mode, inspect `accounts` and set `JMAP_ACCOUNT_ID`:
```bash
curl -sS -H "Authorization: Bearer API_..." \
  https://mail.example.com/.well-known/jmap | jq '.accounts'
```

```dotenv
JMAP_SESSION_URL=https://mail.example.com/.well-known/jmap
JMAP_BEARER_TOKEN=API_...
JMAP_ACCOUNT_ID=<shared-account-id-for-alice>

# Defense in depth on the application side as well
ALLOWED_TARGETS=GitHub,Bank,Bank/HSBC,Bank/CMB,Finance/Bills
# In Option A (shared account), Stalwart EventSource does not emit StateChange for shared accounts;
# use short polling (e.g. SCAN_INTERVAL=30s or 1m) and optionally set JMAP_EVENTSOURCE=false.
JMAP_EVENTSOURCE=false
SCAN_INTERVAL=1m
DRY_RUN=true
```

### Step 5: Verify true server-side isolation
1. Run a dry-run preview first (`DRY_RUN=true` or `--once --dry-run`) and confirm `jmap-sorter` locates the shared `Archive` folder and matches expected emails.
2. Call `Mailbox/get` using the API Key and `JMAP_ACCOUNT_ID` — confirm **`INBOX`, `Sent`, `Drafts`, `Junk`, and `Trash` are NOT returned at all** (or denied by Stalwart).
3. If `jmap-sorter` logs `archive mailbox not found` (e.g., because the shared view strips `role: "archive"` or shows a non-empty `parentId`), inspect the `Mailbox/get` response and adjust sharing or open an issue so we can support the exact shared mailbox shape cleanly.
4. Once verified, set `DRY_RUN=false` and recreate the container:
   ```bash
   docker compose up -d --force-recreate
   ```

---

## Option B (Simpler, Weaker): API Key Directly on Your Main Account

If you choose not to set up a separate service account and mailbox sharing:
- A `Replace`-mode API Key on your main account still strips sending (`EmailSubmission*`), deleting (`jmapEmailDestroy`), IMAP/SMTP/DAV, and all admin (`sys*`) privileges.
- **Limitation**: Stalwart API Key permissions are method-level, so a compromised token **could** still call `Email/query`, `Email/get`, and `Email/set` on `INBOX`. Isolation to `Archive` and `["from", "to", "subject", "mailboxIds"]` is then enforced **only** by `jmap-sorter` itself (hardcoded filters + `ALLOWED_TARGETS` + automated wire tests).

---

## Verified Stalwart Shared-Account Limitations & Recommended Settings

When running **Option A** (dedicated service account + shared `Archive`), the following two Stalwart behaviors were verified against a live server:

1. **JMAP EventSource (`SSE`) does not push `StateChange` to sharees**:
   - The primary account's own API Key receives `StateChange` events normally on `/jmap/eventsource`.
   - The service account (`jmap-sorter@example.com`) only receives periodic `event: ping` keep-alives, never `StateChange` events for the shared account (even with `jmapEmailChanges` and `jmapMailboxChanges` granted).
   - **Recommended setting**: In the Web UI (`/settings`) or `.env`, set **`SCAN_INTERVAL`** to **`30s`** or **`1m`**, and optionally disable **`JMAP_EVENTSOURCE`** (`false`). Polling handles incremental checks cleanly and reliably with negligible overhead.

2. **`Email/queryChanges` may place newly archived emails in `removed` instead of `added`**:
   - Moving an email *into* the shared `Archive` increments `totalEmails` and advances `queryState`, yet Stalwart can report that email ID under `removed` with an empty `added` list.
   - **Built-in handling**: `jmap-sorter` automatically detects this and probes those IDs in `O(1)` (falling back to a full scan only if needed), so **no manual action is required**—just keep polling enabled.

---

## Remaining Protocol Limitation (Both Options)

Neither Stalwart API Key permissions nor JMAP/IMAP mailbox ACLs can restrict reads to message headers while blocking `body`. That privacy constraint is always enforced by `jmap-sorter` itself (hardcoded `properties: ["from", "to", "subject", "mailboxIds"]`, verified by unit tests).
