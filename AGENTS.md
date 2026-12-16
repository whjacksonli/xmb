# AGENTS.md

`xmb`（https://github.com/whjacksonli/xmb）的 AI 协作规则，**唯一权威版本**。
`CLAUDE.md`、`GEMINI.md`、`frontend/CLAUDE.md` 都只是指向本文件的入口，不要在那些文件里另写规则。

## 0. 先读这些
1. [NEXT_ITERATION.md](./NEXT_ITERATION.md)：交接入口和当前状态
2. [design/v2/PLAN.md](./design/v2/PLAN.md)：v2 产品规划和**决策记录**（已确认的事项不要再推翻）
3. [design/v2/P0.md](./design/v2/P0.md)：v2 技术设计和分期任务（按这里的顺序施工）
4. [design/v2/UI.md](./design/v2/UI.md)：新面板设计
5. [CLUSTER_DESIGN.md](./CLUSTER_DESIGN.md)：v1 的 Agent 集群架构（和 v2 冲突时以 v2 为准）
6. [design/architecture.md](./design/architecture.md)：请求生命周期、定时任务、按症状找文件（按需查阅）

## 1. 隔离边界
- 只在 `/Users/wl/Documents/xmb` 内工作。**严禁**读取或修改 `/Users/wl/Desktop/ai修图/3x-ui-lite`（`gzjacktang/3x-ui`）。
- 被控节点只使用 `/usr/local/xmb-agent`、`/etc/xmb-agent` 和 `xmb-agent.service`，不碰 `/usr/local/x-ui`、`/etc/x-ui`。
- 只支持 Linux amd64，系统只支持 Debian/Ubuntu。

## 2. 硬性规则（不可协商）
- **禁止 `//` 行注释**：新增或修改的 Go、TS、TSX 代码一律不写 `//` 行注释，靠命名表达意图。例外只有 `//go:build`、`//go:generate` 等编译指令。HTML 的 `<!-- -->` 可以用。lint 查不出来，需要自己保证。
- **本机不执行 `go test`**：本机只做静态检查和编译检查，完整测试（`go-test`、`race`、`postgres-durable-first`、`fuzz-smoke`、`govulncheck`、`golangci`）由 GitHub Actions CI 执行。
- **Go 工具链**：用缓存的 Go 1.27.4：`/Users/wl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64/bin/go`。
- **生成代码**：`frontend/src/generated/` 由 `tools/openapigen` 从 Go 结构体生成，不能手改。新暴露给前端的结构体要加进 `tools/openapigen/main.go` 的 `StructAllow`，然后执行 `cd frontend && npm run gen`。
- **数据库**：模型改动必须在 `internal/database/db.go` 里写迁移。v2 期间旧列和旧表只停止使用，不删除。
- **语言**：界面只有简体中文。新前端不用 i18n 框架，文案直接写中文。后端只保留 `internal/web/translation/zh-CN.json`。
- **提交规范**：conventional commits（`feat`、`fix`、`refactor`、`chore`、`docs`、`style`），格式为 `<area>: 简短祈使句`，正文写清原因。删除和重构的提交要和功能提交分开。
- **需求变更**：新需求或改变已确认的决策时，先更新 `design/v2/PLAN.md` 的决策记录，再动代码。

## 3. 技术栈
- **后端**：Go 1.27.4（`module github.com/whjacksonli/xmb/v2`）、Gin、GORM。Xray-core 作为子进程由 `internal/xray/process.go` 管理，并引用 `github.com/xtls/xray-core` 的配置类型和 gRPC stats/handler/router API。
- **集群**：单主控面板 + 多个 `xmb-agent`（`cmd/xmb-agent/`）。Agent 通过 WSS 主动外连主控的 HTTPS 端口；协议定义在 `internal/agentproto/`，主控侧在 `internal/web/agenthub/` 和 `internal/web/runtime/agent.go`。
- **存储**：默认 SQLite（Linux 上是 `/etc/xmb/xmb.db`），可选 PostgreSQL（`XMB_DB_TYPE` / `XMB_DB_DSN`，兼容旧 `XUI_DB_TYPE` / `XUI_DB_DSN`）。CGo SQLite 驱动需要 C 编译器，面板二进制不能用 `CGO_ENABLED=0` 构建。
- **前端 v2**：React 19 + Vite + TypeScript + **Tailwind CSS v4 + shadcn/ui（Radix）** + React Flow（`@xyflow/react`）+ Recharts + TanStack Query + react-hook-form + Zod。构建产物输出到 `internal/web/dist/`（gitignored），通过 `embed.FS` 嵌入。详细约定见 [frontend/AGENTS.md](./frontend/AGENTS.md)。
- **v2 已移除 / 待移除**：P1 已移除 MTProto、WireGuard 入站、LDAP、NordVPN、原版 mTLS 多面板节点、Ant Design 前端、en-US 翻译和系统探针指标；旧版 UFW 防火墙（`internal/web/service/firewall/`）将在 P3 切换 nftables 时移除，**不要再给它新增代码**。Xray 出站里的 WireGuard（WARP）保留。

## 4. 目录速览
- `main.go`：入口和 `xmb` CLI（run、migrate、migrate-db、setting、cert）
- `cmd/xmb-agent/`：被控节点守护进程（`client.go` 是 WSS 和 RPC 分发，`supervisor.go` 管理 Xray）
- `internal/agentproto/`：主控和 Agent 的协议（信封、方法、载荷）
- `internal/config/`：环境变量解析
- `internal/database/` + `model/`：GORM 模型和迁移
- `internal/xray/`：Xray 进程、配置生成、gRPC API
- `internal/web/controller/`：面板和 REST API（OpenAPI 在 `/panel/api/openapi.json`）
- `internal/web/service/`：业务逻辑（入站、客户端、节点、`node_agent.go`、`sub_service.go`、`reality_scan.go`、`port_conflict.go`…）
- `internal/web/job/`：定时任务
- `internal/web/runtime/`：`Local` / `Agent` 运行时抽象和 `Manager`
- `frontend/`：前端源码
- `tools/openapigen/`：Go 结构体生成前端类型和 Zod/JSON schema
- `design/`：设计文档

## 5. Go 约定
- 测试只用标准库 `testing`（不用 testify），表驱动加 `t.Run` 子测试，辅助函数加 `t.Helper()`。断言具体值、具体错误类型或输出字符串，不要只判断 `err != nil`。
- 尽量用真实依赖：临时数据库用 `database.InitDB(filepath.Join(t.TempDir(), "x-ui.db"))` 加 `t.Cleanup(func() { _ = database.CloseDB() })`；HTTP 用 `httptest`。
- 测试照常编写（CI 会跑），本机只用 `go test -c` 确认能编译。
- 代码需要通过 `golangci-lint run`（gofumpt + goimports），对应 `make lint`。

## 6. 本地验证门槛
```sh
mkdir -p internal/web/dist && touch internal/web/dist/.gitkeep
GO=/Users/wl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64/bin/go
$GO run ./tools/openapigen
gofmt -s -l .
$GO vet ./...
$GO build ./...
$GO test -c -o /dev/null ./internal/web/service/
cd frontend && npm run lint && npm run typecheck && npm test && npm run build
```
- `go test -c` 一次只能编译一个包。改了哪些包，就对哪些包逐个执行；只编译不运行。
- `XMB_DEBUG=true`（兼容旧 `XUI_DEBUG=true`）时，HTML 来自启动时嵌入的文件，JS/CSS 从磁盘读取。所以 `npm run build` 之后必须重启 `go run .`，否则会白屏，并出现 404。

## 7. 完成标准（推送或开 PR 前）
1. `npm run gen` 之后，`frontend/src/generated` 的 `git diff` 是干净的。
2. 第 6 节的检查全部通过。
3. 改动范围内没有新增 `//` 行注释（可以用 `git diff -U0 | grep -E '^\+.*[^:]//'` 自查）。
4. 改动聚焦：重构和功能分开，删除批次独立提交。
5. GitHub Actions CI 全绿。
6. 如果完成的是 P0 第 8 节里的某项任务，勾选对应条目。
