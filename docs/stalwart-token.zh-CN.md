# Stalwart 最小权限配置与 `Archive` 隔离指南

[English](./stalwart-token.md) | **简体中文**

如果直接在**主邮箱账号**上创建 API Key，哪怕切到 `Replace` 白名单模式，Stalwart 的 `jmap*` 权限仍然是**方法级**而非**目录级**的——**一旦 Token 泄露，它依然可以调用 `Email/query` / `Email/get` / `Email/set` 去读写或移动你的 `INBOX`**。

要想在 **Stalwart 服务端层面彻底隔离 `INBOX`、`Sent`、`Drafts`、`Junk`、`Trash`**，请使用 **方案 A（强烈推荐）**：独立空服务账号 + 仅共享 `Archive` 文件夹 ACL。

---

## 方案 A（强烈推荐）：独立服务账号 + 仅共享 `Archive`

Stalwart 原生支持 **JMAP Mail Sharing（`urn:ietf:params:jmap:mail:share`）** 与 **IMAP ACL（RFC 4314）**，底层共用同一套文件夹级权限。

### 架构示意
```text
你的主账号 (alice@example.com)
  ├── INBOX       （未共享 —— 对 jmap-sorter 彻底不可见、不可碰）
  ├── Sent        （未共享）
  ├── Drafts      （未共享）
  ├── Junk        （未共享）
  ├── Trash       （未共享）
  └── Archive     ── 仅通过 ACL / shareWith 共享 ──▶  jmap-sorter@example.com（空服务账号）
        └── ...                                         └── API Key（Replace 模式 + IP / 过期限制）
```

### 第 1 步：新建空的专用服务账号，并锁定账号本身的权限
在 Stalwart 中新建独立账号（**Management → Directory → Accounts**），例如 `jmap-sorter@example.com`：
- 保持该账号自身邮箱为空（不收信、无别名）。
- **不要**加入管理员或业务群组，**不要**授予 `impersonate` 或任何 `sys*` 管理权限。
- 将**账号本身**的 `permissions` 设为 **`Replace`**（白名单模式，或绑定一个同样只含以下权限的自定义 Role）：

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

  - **`authenticate` 必须保留**，否则账号无法登录任何协议（包括 JMAP）。
  - **推荐省略 `jmapMailboxCreate`**：改用 Web 页面「新建并共享 Archive 子目录」面板创建子目录（防止服务账号在共享 `Archive` 下建出自己看不见的幽灵子目录）。
  - 若永久只跑 `DRY_RUN=true`，也可以同时移除 `jmapEmailUpdate`。
  - 如果你的 Stalwart 版本在 `Replace` 列表里单独拆出了 Session / EventSource 权限，再按需补勾对应项。
  - 其余所有权限（`imapAuthenticate`、`pop3*`、`emailSend`、`smtp*`、`sieve*`、`dav*`、`jmapEmailCreate`、`jmapEmailDestroy`、`jmapEmailSubmission*`、`jmapMailboxUpdate`、`jmapMailboxDestroy`、`jmapBlob*`、`jmapIdentity*`、`jmapSieveScript*`、`impersonate`、`sys*`）在**账号层面即全部禁用**。

  > **备选（`Merge` 黑名单过渡）**：若在你的 Stalwart 版本中用 `Replace` 一开始不便确定全部底层权限名，可先用 **`Merge`** 模式，在 `disabledPermissions` 中显式禁用 `imapAuthenticate`、`emailSend`（以及 `pop3*`、`sieve*`、`dav*`、`jmapEmailDestroy` 等），跑通后再收紧为 `Replace`。因为 **API Key 的权限永远不可能超过所属账号本身的权限**，所以把权限锁死在账号层本身是最稳的底线。

### 第 2 步：**仅**把 `Archive` 共享给 `jmap-sorter@example.com`
在 `alice@example.com` 下（通过支持 JMAP Sharing 或 IMAP ACL 的客户端），**只共享 `Archive`** 给 `jmap-sorter@example.com`。

> **严禁**共享 `INBOX`、`Sent`、`Drafts`、`Junk`、`Trash`。

仅授予最小邮箱级权利（ACL）：

| JMAP `MailboxRights` | IMAP ACL (RFC 4314) | 是否需要 | 用途 |
| --- | --- | --- | --- |
| `mayReadItems` | `l` + `r` | **需要** | 看到 `Archive` 并读取邮件元数据（`from`、`to`、`subject`、`mailboxIds`） |
| `mayAddItems` | `i` | **需要** | 把命中的邮件移入目标 `Archive/<子文件夹>` |
| `mayRemoveItems` | `t` / `e` | **需要** | 把命中的邮件移出源目录（完成 MOVE） |
| `mayCreateChild` | `k` | 不推荐 / 无需 | 改用 Web 页面「新建并共享 Archive 子目录」面板即可，无需授予此项 |
| `maySetSeen` | `s` | **不给** | 禁止修改已读/未读状态 |
| `maySetKeywords` | `w` | **不给** | 禁止修改星标/标签 |
| `mayDelete` / `mayRename` | `x` | **不给** | 禁止删除或重命名 `Archive` 目录本身 |
| `mayAdmin` | `a` | **不给** | 禁止修改 ACL 权限 |
| `maySubmit` | — | **不给** | 禁止代表你发信 |

> **Stalwart 共享子目录重要特性**：如果由低权限服务账号自己在共享的 `Archive` 下通过 `Mailbox/set` 新建子文件夹，Stalwart **不会**自动把父目录 `Archive` 的 `shareWith` 继承给新建目录，结果会报 `You are not allowed to add messages to mailbox ...`。因此推荐做法是：
> 1. **不要**给 `jmap-sorter@example.com` 授予 `jmapMailboxCreate`（`mayCreateChild`）。
> 2. 直接在 `jmap-sorter` Web 页面底部的 **「新建并共享 Archive 子目录」** 面板里，填入新路径（如 `Bank/HSBC`）和**原主账号的临时 API Key**：该密钥**只保存在浏览器当前页内存中**（不落盘、不进服务端存储，刷新或关闭页面即消失），同一页面连续建多个目录不用重复输入，后端会自动创建多级子目录并精确补上 `mayReadItems + mayAddItems + mayRemoveItems` 共享权限。
> 3. Web 规则编辑页只允许从**已有且具备 `mayAddItems` 写入权**的目录列表里选择目标目录。

### 第 3 步：在 `jmap-sorter@example.com` 上创建 API Key
**不要**在主账号 `alice@example.com` 上建 Key，而是建在 **`jmap-sorter@example.com`** 上：

1. 因为**第 1 步已经用 `Replace` 把 `jmap-sorter@example.com` 账号本身锁死了**，这里 API Key 直接选 **`Inherit`（继承）** 即可——生效权限完全一样，不用把同一份白名单维护两遍。
   - **只有**你想让某个 Key 比账号权限**更窄**时，才需要在 Key 上单独用 **`Replace`**（例如：临时签发一个去掉 `jmapEmailUpdate` 的只读预览 Key，或者建好子目录后单独去掉 `jmapMailboxCreate`）。
2. 附加 **`allowedIps`**（运行 `jmap-sorter` 的宿主机 IP）与 **`expiresAt`**（建议 90–180 天定期轮换）。

> 说明：API Key 永远不可能超过所属账号的权限，因此「账号 `Replace` + API Key `Inherit`」已经达到完全相同的最小权限效果，而且更简洁不易漏配。

### 第 4 步：在 Web 初始化向导中选择共享账号（无需 `.env`）
使用 Web 页面时，**完全不需要填写 `.env` 或手动 `curl` 查 `accountId`**：
1. 直接启动 `jmap-sorter`，打开 `http://127.0.0.1:8080` 进入 `/onboarding`。
2. 在 **第 3 步** 填入 API Key 并点击 **「验证权限」**，向导会自动列出所有可见账号，并直观标出 **`Archive 已找到`** 与 **`未暴露 INBOX` / `警告：可见 INBOX`**。
3. 在 **第 4 步** 选中 `alice@example.com` 对应的共享账号并点击 **「完成初始化」**（API Key 会经 `AES-256-GCM` 加密保存至 `/data/config.json`）。

*（可选）* 如果使用无头 `.env` 预配置或 CLI `--once` 模式，可通过下述命令查出共享 `accountId` 后写入 `.env`：
```bash
curl -sS -H "Authorization: Bearer API_..." \
  https://mail.example.com/.well-known/jmap | jq '.accounts'
```

```dotenv
JMAP_SESSION_URL=https://mail.example.com/.well-known/jmap
JMAP_BEARER_TOKEN=API_...
JMAP_ACCOUNT_ID=<alice的共享accountId>

# 应用侧再叠加一层目标子目录白名单
ALLOWED_TARGETS=GitHub,Bank,Bank/HSBC,Bank/CMB,Finance/Bills
# 方案 A（共享账号）下 Stalwart EventSource 不会向共享接收方推送 StateChange；
# 建议改用较短的定时轮询（如 SCAN_INTERVAL=30s 或 1m），并按需关闭 JMAP_EVENTSOURCE。
JMAP_EVENTSOURCE=false
SCAN_INTERVAL=1m
DRY_RUN=true
```

### 第 5 步：验证服务端硬隔离
1. 先用 `DRY_RUN=true`（或 `--once --dry-run`）试跑，确认能找到共享的 `Archive` 并正确匹配规则。
2. 用该 API Key + `JMAP_ACCOUNT_ID` 调一次 `Mailbox/get`，确认返回列表里**根本没有 `INBOX`、`Sent`、`Drafts`、`Junk`、`Trash`**。
3. 若报 `archive mailbox not found`（例如共享视图里清空了 `role: "archive"` 或 `parentId` 非空），查看 `Mailbox/get` 返回结构并反馈，我们按你的实际共享返回兼容即可。
4. 验证无误后改为 `DRY_RUN=false` 并重建容器：
   ```bash
   docker compose up -d --force-recreate
   ```

---

## 方案 B（更简单，隔离较弱）：直接在主账号建受限 API Key

如果不想维护第二个服务账号和共享 ACL：
- 在主账号用 `Replace` 模式仍可剥离发信（`EmailSubmission*`）、删信（`jmapEmailDestroy`）、IMAP/SMTP/DAV 与所有 `sys*` 管理权限。
- **局限**：无法在服务端阻止该 Token 读写或移动 `INBOX`。此时“仅动 `Archive`”完全依赖 `jmap-sorter` 应用自身的代码约束（硬编码 `inMailbox: archiveID` + `ALLOWED_TARGETS` + 单元测试断言）。

---

## 实测确认的 Stalwart 共享账号行为与建议配置

在**方案 A**（独立服务账号 + 仅共享 `Archive`）下，经真实 Stalwart 环境验证，存在以下两个行为特点：

1. **EventSource（SSE）不会向共享接收方推送 `StateChange`**：
   - 主账号自己的 API Key 连接 `/jmap/eventsource` 时能正常收到 `StateChange` 事件。
   - 共享接收方服务账号（`jmap-sorter@example.com`）只会持续收到 `event: ping` 心跳，即使补齐 `jmapEmailChanges`、`jmapMailboxChanges` 权限也不会收到共享账号的 `StateChange`。
   - **建议配置**：在 Web 设置页（`/settings`）或 `.env` 中将 **`SCAN_INTERVAL`** 设为 **`30s`** 或 **`1m`**，并可选择关闭 **`JMAP_EVENTSOURCE`**（`false`）。定时增量轮询开销极低，且能稳定及时地捕获新归档邮件。

2. **`Email/queryChanges` 可能将新移入 `Archive` 的邮件放在 `removed` 而非 `added` 中**：
   - 实测将邮件移入共享 `Archive` 后，`totalEmails` 会递增、`queryState` 会前进，但 Stalwart 返回的 `Email/queryChanges` 里该邮件 ID 会出现在 `removed` 且 `added` 为空。
   - **内置兼容**：`jmap-sorter` 已自动针对该情况做 `O(1)` 探测（必要时自动回退全量），**无需用户手动干预**，保持定时轮询开启即可。

---

## 两种方案共有的协议边界

无论是 Stalwart API Key 权限还是 JMAP/IMAP 邮箱 ACL，协议本身都无法做到“只允许读邮件头、禁止读正文 `body`”。因此“零正文读取”仍由 `jmap-sorter` 代码硬编码 `properties: ["from", "to", "subject", "mailboxIds"]` 并配合单元测试保障。
