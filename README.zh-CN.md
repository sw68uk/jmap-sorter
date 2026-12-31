# jmap-sorter

[English](./README.md) | **简体中文**

一个极简、零第三方依赖的 Go 小工具，仅通过 **JMAP** 连接 Stalwart，自动将 **`Archive` 根目录** 下的邮件 **MOVE** 到白名单内的多级 **`Archive/<子文件夹>`**，并内置响应式 Web 规则管理页。

## 安全与隐私保障

- **仅扫描 Archive 根目录**：`Email/query` 与 `Email/queryChanges` 严格限定 `inMailbox: archiveID`（按 RFC 8620 §5.5 不递归子文件夹），且 `Email/get` 返回后会在本地二次校验。绝不扫描 `INBOX`、`Sent`、`Drafts`、`Junk`、`Trash` 及已有子文件夹。
- **绝不拉取正文**：`Email/get` 硬编码仅请求 `["from", "mailboxIds"]`，绝不读取主题、正文、HTML 或附件。
- **只 MOVE 不删信**：`Email/set` 仅更新 `mailboxIds/<archiveID>: null` 与 `mailboxIds/<targetID>: true`，不改 `keywords`（如已读状态），绝不调用 `destroy`。
- **目标白名单**：规则目标必须为 `Archive/<子文件夹>`（支持多级如 `Archive/Finance/Bills`），拦截路径穿越与非法段。可通过 `ALLOWED_TARGETS` 叠加部署级白名单。
- **极小攻击面**：零第三方 Go 依赖、`CGO_ENABLED=0` 纯静态单文件、`FROM scratch` 镜像（UID `65532`）、加固 `compose.yaml`（`read_only`、`cap_drop: ALL`、`no-new-privileges`）。
- **Web 登录安全**：首次启动自动生成高熵随机管理员用户名与密码，**仅打印一次到 stdout**，仅将加盐 `PBKDF2-SHA256` 哈希写入 `/data/auth.json`（权限 `0600`）。采用独立 `/login` 表单登录页 + `HttpOnly`、`SameSite=Strict` Session Cookie（不使用 HTTP Basic Auth 弹窗），配合严格 CSP、同源 CSRF 校验和登录失败限流。

## 核心特性

- **4 种规则匹配模式**（按列表顺序 First-Match-Wins）：
  - `domain_and_subdomains`（**默认推荐**）：`github.com` 同时匹配 `github.com` 与任意层级 `*.github.com`（不匹配 `notgithub.com`）。
  - `exact`：精确邮箱（`noreply@github.com`）。
  - `domain`：仅主域名（裸域 `github.com`）。
  - `subdomain`：仅子域名（`*.github.com`，不含裸域）。
- **大 Archive 高效执行**：
  - 日常稳态走 `Email/queryChanges` 增量扫描，开销 `O(新增归档邮件)`。
  - 全量扫描采用 `#ids` 方法链合并请求、单批打包 `Email/set`、`anchor` 分页（遇 `anchorNotFound` 自动回退 `position`），并在扫描末尾以起点快照 `startQueryState` 执行收尾 `queryChanges` 补跑，确保扫描途中归档的旧邮件也不会漏扫。
  - 支持 JMAP `EventSource`（SSE，RFC 8620 §7.3）实时监听与防抖触发，不支持时自动降级为定时轮询兜底。
  - 扫描途中修改规则会立即中止旧扫描，并以最新 `rulesRevision` 重新启动 `Archive` 根目录全量扫描。
  - **重整已分类目录（`mode: "reorganize"`）**：支持显式按新规则重跑 `Archive` 及其子文件夹（也可限定到某个子树，例如把之前统一放进 `Archive/Bank` 的邮件按新规则细分到 `Archive/Bank/HSBC`、`Archive/Bank/CMB`）。已在目标目录的邮件自动跳过，未命中规则的邮件原地保留，严禁触碰 `INBOX` 等外部目录。支持 Web 页一键操作（含 Dry-run 预览）与 CLI 参数（`--once --reorganize --reorganize-scope Archive/Bank`）。
  - 自适应批大小：未显式配置 `BATCH_SIZE` 时，优先使用服务端声明的 `min(maxObjectsInGet, maxObjectsInSet)`（服务端未提供时回退 `200`）；显式配置且低于服务端上限时，Web 页会提示建议提高或取消显式限制。
- **Dry-run 预览**：支持 `--dry-run` CLI 参数、`DRY_RUN=true` 及 Web 页预览按钮。不建文件夹、不移信、不推进扫描状态。
- **embed Web 管理页**：响应式深浅色自适应、无外部 CDN、浏览器本地时区渲染时间，支持实时进度、规则增删改/启用停用/上下排序、手动触发以及不含主题正文的分类记录查询。

## 快速部署（Docker Compose）

1. 复制环境变量模板并填写 JMAP 地址与认证信息：
   ```bash
   cp .env.example .env
   ```
   > Web 管理页管理员账号和密码**不需要**写入 `.env`。首次启动时自动生成随机强密码，在日志中打印**一次**，仅将哈希保存到 `/data/auth.json`（`0600`）。

2. 创建数据目录并启动容器：
   ```bash
   mkdir -p data
   docker compose up -d
   docker compose logs -f jmap-sorter
   ```
   > `compose.yaml` 默认拉取 `ghcr.io/sw68uk/jmap-sorter:latest`（仅在发布 `v*` Tag 时更新）；使用最新 `main` 分支可改为 `:main`，也可取消注释 `build:` 改为本地构建。

3. 打开 `http://127.0.0.1:8080`，使用首次启动日志中的账号密码登录并配置规则。请仅将 `8080` 暴露给本机/内网（若置于 HTTPS 反向代理后，建议设置 `COOKIE_SECURE=true`）。

## CLI 单次预览

```bash
JMAP_SESSION_URL=https://mail.example.com/.well-known/jmap \
JMAP_BEARER_TOKEN=... \
./jmap-sorter --data-dir ./data --once --dry-run
```

## 环境变量说明

| 变量 | 必填 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `JMAP_SESSION_URL` | 是 | - | JMAP Session 发现地址（如 `https://mail.example.com/.well-known/jmap`） |
| `JMAP_BEARER_TOKEN` | 二选一 | - | Bearer Token（优先级高于 App Password） |
| `JMAP_USERNAME` | 二选一 | - | JMAP 用户名（配合 `JMAP_APP_PASSWORD`） |
| `JMAP_APP_PASSWORD` | 二选一 | - | 独立 App Password |
| `JMAP_ACCOUNT_ID` | 否 | 自动发现 | 覆盖 `primaryAccounts["urn:ietf:params:jmap:mail"]` |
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
