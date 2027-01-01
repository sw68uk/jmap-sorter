# jmap-sorter

[English](./README.md) | **简体中文**

一个极简、零第三方依赖的 Go 小工具，仅通过 **JMAP** 连接 Stalwart，自动将 **`Archive` 根目录** 下的邮件 **MOVE** 到白名单内的多级 **`Archive/<子文件夹>`**，并内置响应式 Web 规则管理页。

## 安全与隐私保障

- **仅扫描 Archive 根目录**：`Email/query` 与 `Email/queryChanges` 严格限定 `inMailbox: archiveID`（按 RFC 8620 §5.5 不递归子文件夹），且 `Email/get` 返回后会在本地二次校验。绝不扫描 `INBOX`、`Sent`、`Drafts`、`Junk`、`Trash` 及已有子文件夹。
- **绝不拉取正文**：`Email/get` 硬编码仅请求 `["from", "to", "subject", "mailboxIds"]`，绝不读取正文、HTML 或附件。`history.json` 与规则建议预览中的 `subject` 均自动识别验证码/OTP 并打码（`***`）及按字符截断（≤ 120 字符），且绝不写入 `slog` 日志（可通过 `HISTORY_INCLUDE_SUBJECT=false` 关闭落盘）。
- **只 MOVE 不删信**：`Email/set` 仅更新 `mailboxIds/<archiveID>: null` 与 `mailboxIds/<targetID>: true`，不改 `keywords`（如已读状态），绝不调用 `destroy`。
- **目标白名单**：规则目标支持 `Archive` 本身或 `Archive/<子文件夹>`（支持多级如 `Archive/Finance/Bills`），拦截路径穿越与非法段。可通过 `ALLOWED_TARGETS` 叠加部署级白名单。
- **极小攻击面**：零第三方 Go 依赖、`CGO_ENABLED=0` 纯静态单文件、`FROM scratch` 镜像（UID `65532`）、加固 `compose.yaml`（`read_only`、`cap_drop: ALL`、`no-new-privileges`）。
- **Web 登录安全与密钥加密**：内置 4 步 **Web 初始化向导**（`/onboarding`），**使用 Web 页面时无需配置任何环境变量**。首次启动自动生成高熵随机管理员用户名与密码并直接明文预填在第 1 步表单中（可直接修改），保存后立即擦除明文，仅将加盐 `PBKDF2-SHA256` 哈希写入 `/data/auth.json`（`0600`）；Stalwart API Key 通过 `/data/master.key`（`0600`）经 `AES-256-GCM` 加密保存至 `/data/config.json`（`0600`）。采用独立 `/login` 表单登录页 + `HttpOnly`、`SameSite=Strict` Session Cookie（不使用 HTTP Basic Auth 弹窗），配合严格 CSP、同源 CSRF 校验和登录失败限流。

## 核心特性

- **分组嵌套规则引擎（v2）**：
  - **支持字段**：`from`（发件人）、`to`（收件人）、`subject`（主题）；空字段不参与任何匹配（包括取反规则）。
  - **地址匹配模式**（按精确度自动排序）：`exact`、`exact_with_subaddress`（按 RFC 5233 自动剥离 `+tag`）、`domain`、`subdomain`（`*.`）、`domain_and_subdomains`（**默认推荐**）。
  - **主题匹配模式**（不区分大小写，按精确度自动排序）：`subject_exact`、`subject_prefix`、`subject_suffix`、`subject_contains`。
  - **分组拖拽、嵌套与 `skip` 动作**：顶层规则按目标文件夹分组（支持 `Archive` 本身；`action: "skip"` 归入「跳过（继续匹配）」专属分组）。跨组按拖拽顺序匹配（新建子文件夹分组默认排在父文件夹上方）；组内与同层子规则按「`from → to → subject` → 模式精确度 → `pattern` 长度降序 → 正向优先于取反」自动排序。支持最多 **4 层**嵌套，内层子规则（深度 ≥ 2）支持取反（`negate`）。旧版 v1 `rules.json` 启动时自动无损升级（首次写入前自动备份 `rules.v1.bak.json`）。
- **规则建议（Rule Suggestions）**：
  - 按指定 `Archive` 范围采样邮件（纯内存 15 分钟 TTL 会话，不落盘，支持 `1,000 / 5,000 / 全部` 上限），统计命中最多且去重后保留精确度最高的 3 种模式；支持「换 3 种」、展开预览 `From / To / Subject`（已验证码打码）、编辑后实时预览、最多 4 层嵌套下钻（地址字段不重复，`subject` 支持多层重复并仅提取高频公共前缀），以及一键保存为成品规则。
- **大 Archive 高效执行**：
  - 日常稳态走 `Email/queryChanges` 增量扫描，开销 `O(新增归档邮件)`。
  - 全量扫描采用 `#ids` 方法链合并请求、单批打包 `Email/set`、`anchor` 分页（遇 `anchorNotFound` 自动回退 `position`），并在扫描末尾以起点快照 `startQueryState` 执行收尾 `queryChanges` 补跑，确保扫描途中归档的旧邮件也不会漏扫。
  - 支持 JMAP `EventSource`（SSE，RFC 8620 §7.3）实时监听与防抖触发，不支持时自动降级为定时轮询兜底。
  - 扫描途中修改规则会立即中止旧扫描，并以最新 `rulesRevision` 重新启动 `Archive` 根目录全量扫描。
  - **重整已分类目录（`mode: "reorganize"`）**：支持显式按新规则重跑 `Archive` 及其子文件夹（也可限定到某个子树，例如把之前统一放进 `Archive/Bank` 的邮件按新规则细分到 `Archive/Bank/HSBC`、`Archive/Bank/CMB`）。已在目标目录的邮件自动跳过，未命中规则的邮件原地保留，严禁触碰 `INBOX` 等外部目录。支持 Web 页一键操作（含 Dry-run 预览）与 CLI 参数（`--once --reorganize --reorganize-scope Archive/Bank`）。
  - 自适应批大小：未显式配置 `BATCH_SIZE` 时，优先使用服务端声明的 `min(maxObjectsInGet, maxObjectsInSet)`（服务端未提供时回退 `200`）；显式配置且低于服务端上限时，Web 页会提示建议提高或取消显式限制。
- **Dry-run 预览**：支持 `--dry-run` CLI 参数、`DRY_RUN=true` 及 Web 页预览按钮。不建文件夹、不移信、不推进扫描状态。
- **embed Web 管理页**：
  - **4 步初始化向导（`/onboarding`）与系统设置页（`/settings`）**：页面内设置或修改管理员用户名/密码、输入 Stalwart Base URL 自动发现 JMAP Session、非破坏性验证 API Key 权限是否充足、列出并选择目标账号（同时提示是否暴露 `INBOX` 以便核查 ACL 隔离）。
  - **监控启停与安全保护**：提供「开始/停止监控与轮询」开关；规则列表为空（或无启用规则）时禁止开启监控或执行扫描；修改规则前需先停止监控与轮询。
  - **可写目录下拉选择与「新建并共享子目录」**：编辑规则时仅可从已验证具备 `mayAddItems` 写入权的 `Archive/<子文件夹>` 列表里选择目标目录；在受限共享 `Archive` 模式下，可在 Web 页输入原主账号临时 API Key（**仅存于当前页面内存，刷新或关闭即销毁，绝不落盘**）一键创建多级子目录并自动授予 `mayReadItems + mayAddItems + mayRemoveItems`。
  - **紧凑手风琴折叠界面**：「分类规则」面板整体默认折叠，开启监控时自动折叠；目标文件夹分组与嵌套规则组均为手风琴（同时只展开一组），支持原生拖拽调整分组顺序，父规则展开后严格按「父条件 → 子规则列表 → 父兜底动作」展示，后台轮询刷新绝不重置折叠状态。
  - 响应式深浅色自适应、无外部 CDN、浏览器本地时区渲染时间，支持实时进度、规则增删改/嵌套/启停、手动触发以及已打码主题的历史记录查询（不含正文）。

## 快速部署（Docker Compose）

**通过 Web 向导初始化时，不需要创建 `.env`，也可以不传任何环境变量**（`compose.yaml` 中 `.env` 为可选）。

1. 创建数据目录并直接启动容器：
   ```bash
   mkdir -p data
   docker compose up -d
   ```
   > `compose.yaml` 默认拉取 `ghcr.io/sw68uk/jmap-sorter:latest`（仅在发布 `v*` Tag 时更新）；使用最新 `main` 分支可改为 `:main`，也可取消注释 `build:` 改为本地构建。*（若置于 HTTPS 反向代理后，可按需复制 `.env.example` 为 `.env` 并设置 `COOKIE_SECURE=true`。）*

2. 打开 `http://127.0.0.1:8080` 按 `/onboarding` 4 步向导完成配置（请仅将 `8080` 暴露给本机/内网）：
   - **第 1 步**：查看或修改预填的随机管理员用户名与密码。
   - **第 2 步**：输入 Stalwart Base URL（自动探测 `/.well-known/jmap`）。
   - **第 3 步**：填写 Stalwart API Key，自动验证权限（权限不足会阻断进入下一步）。
   - **第 4 步**：从可用账号列表中选择要管理归档的账号（支持共享账号）。

3. 添加并启用至少一条规则后，点击 **「开始监控与轮询」** 即可运行；后续可随时在 **「系统设置」**（`/settings`）修改全部连接配置或用户名密码。

> 关于如何在 Stalwart **服务端层面将权限彻底隔离到 `Archive`**（使 `INBOX` 完全不可见、不可碰），请见 **[Stalwart 最小权限配置与 `Archive` 隔离指南](./docs/stalwart-token.zh-CN.md)**。

## CLI 单次预览

```bash
JMAP_SESSION_URL=https://mail.example.com/.well-known/jmap \
JMAP_BEARER_TOKEN=... \
./jmap-sorter --data-dir ./data --once --dry-run
```

## 环境变量说明

使用 Web 初始化向导与「系统设置」页面时，**下表所有环境变量均为可选**；`JMAP_*` 仅用于首次启动无头预配置或 CLI `--once` 模式。

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `JMAP_SESSION_URL` | 仅 CLI / 无头预配 | - | JMAP Session 发现地址（如 `https://mail.example.com/.well-known/jmap`） |
| `JMAP_BEARER_TOKEN` | 仅 CLI / 无头预配 | - | Bearer Token（优先级高于 App Password） |
| `JMAP_USERNAME` | 仅 CLI / 无头预配 | - | JMAP 用户名（配合 `JMAP_APP_PASSWORD`） |
| `JMAP_APP_PASSWORD` | 仅 CLI / 无头预配 | - | 独立 App Password |
| `JMAP_ACCOUNT_ID` | 否 | 自动 / 页面选择 | 覆盖 `primaryAccounts["urn:ietf:params:jmap:mail"]` |
| `LISTEN_ADDR` | 否 | `:8080` | Web 管理服务监听地址 |
| `COOKIE_SECURE` | 否 | `false` | 强制为 Session Cookie 附加 `Secure` 属性 |
| `DATA_DIR` | 否 | `/data` | 持久化目录（`auth.json`、`rules.json`、`state.json`、`history.json`） |
| `SCAN_INTERVAL` | 否 | `5m` | 定时兜底轮询间隔 |
| `JMAP_EVENTSOURCE` | 否 | `true` | 是否启用 JMAP SSE 实时监听 |
| `EVENTSOURCE_DEBOUNCE` | 否 | `3s` | SSE 变更事件防抖时间 |
| `BATCH_SIZE` | 否 | 自动（`200`） | 留空时优先采用服务端 `min(maxObjectsInGet, maxObjectsInSet)` |
| `BATCH_PAUSE_MS` | 否 | `50` | 全量扫描批次间微节流毫秒数（`0` 关闭） |
| `ALLOWED_TARGETS` | 否 | 空 | 可选逗号分隔的 `Archive/` 相对子路径白名单 |
| `HISTORY_LIMIT` | 否 | `200` | `history.json` 保留的最近记录条数 |
| `HISTORY_INCLUDE_SUBJECT` | 否 | `true` | 是否在 `history.json`（`0600`）中保存验证码打码并截断后的 `subject`（≤ 120 字符） |
| `DRY_RUN` | 否 | `false` | 全局只读预览模式 |

## 开发与 CI/CD

```bash
go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" ./cmd/jmap-sorter
```

- **CI**（`.github/workflows/ci.yml`）：只读权限 `contents: read`，执行 `go vet`、`go test -race` 与 `CGO_ENABLED=0` 静态编译。
- **Dependabot**（`.github/workflows/dependabot.yml`）：每周检查 `github-actions`、`gomod`、`docker`（目标分支 `main`），按 `*-minor-patch` 分组。
- **Dependabot Auto-Merge**（`.github/workflows/dependabot-auto-merge.yml`）：使用 `pull_request`（非 `pull_request_target`），对 semver minor/patch 与 `*-minor-patch` 分组自动 squash 合并。
- **Docker Build & Push**（`.github/workflows/docker.yml`）：构建多架构 `linux/amd64,linux/arm64` 镜像并推送 GHCR（`main` 打 `:main`，`v*` Tag 打 `:latest` + semver）。`main` 分支会等待 CI `success` 与 CodeQL（`dynamic/github-code-scanning/codeql`）`success`，且若 `main` 存在 open 的 `high`/`critical` CodeQL 告警则阻断构建。
  > 提示：请在 GitHub 仓库 **Settings → Code security** 中开启 CodeQL 默认分析，以使 `main` 构建门禁正常工作。

## AI 使用说明

本项目的部分架构设计、Go 代码实现、内嵌 Web 管理页、测试与中英文文档在 AI 编程工具辅助下完成，并在发布前经过人工审阅、测试与安全核查。

## 开源许可

本项目基于 [MIT License](./LICENSE) 开源。
