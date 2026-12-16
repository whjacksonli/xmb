# XMB v2

XMB 是面向个人与团队多机场景的**以节点和线路为中心的 [Xray-core](https://github.com/XTLS/Xray-core) 集群控制台**，采用「**单主控面板 + 轻量 `xmb-agent` 反向 WSS 集群**」架构，与原有单机仓库 `gzjacktang/3x-ui` 完全隔离、互不覆盖。

主控本机作为受保护的本地节点（`mode = local`）统一纳入节点列表与拓扑管理；被控节点仅部署静态单二进制 `xmb-agent`（独立使用 `/usr/local/xmb-agent`、`/etc/xmb-agent` 与 `xmb-agent.service`），通过主控现有 HTTPS 端口主动建立反向 WSS 长连接，被控端零监听管理端口，断网期间本地 Xray 与防火墙自治运行。

面板仅提供**简体中文**界面，采用 Komari 风格的毛玻璃（Glassmorphism）设计（默认浅色，支持深色切换），专注代理节点、中转隧道、防火墙、流量配额与订阅编排，**不包含 CPU / 内存 / 硬盘等主机探针监控**。

> [!IMPORTANT]
> 本项目仅供个人学习与研究使用，请勿用于任何违法违规用途。

## 界面预览

| 总览仪表盘（浅色 · 迷你拓扑与实时告警） | 总览仪表盘（深色） |
|---|---|
| ![总览仪表盘（浅色）](media/01-overview-light.png) | ![总览仪表盘（深色）](media/01-overview-dark.png) |

| 中转与落地拓扑画布（浅色） | 中转与落地拓扑画布（深色） |
|---|---|
| ![拓扑画布（浅色）](media/02-topology-light.png) | ![拓扑画布（深色）](media/02-topology-dark.png) |

| 节点 7 标签页工作台 | `⌘K` 全局命令面板 |
|---|---|
| ![节点详情工作台](media/03-node-detail-light.png) | ![全局命令面板](media/04-command-palette-light.png) |

## 核心特性

- **统一节点模型与月度额度**：主控本机、远端 `xmb-agent` 节点与自定义前置机共享统一的节点卡片、地区国旗、同步状态追踪及月度流量额度（支持双向累加、仅计出站、单向取较大值三种口径，支持按重置日自动清零及超额告警或自动停用入站与转发），所有受控节点均可自由配置入站与转发，无功能性角色限制。
- **可视化节点图与多跳中转隧道编排**：基于 React Flow 的按实际转发链路自动分层有向无环图（DAG），从中转节点拖线到目标落地入站或上游转发即可热下发 Xray `tunnel` 端口转发并自动注入 `fwd-* → direct` 前置保护规则；Agent 每 30 秒执行三次 TCP 握手取中位数上报延迟与丢包火柴条。
- **单节点独立出站分流与远端 REALITY 探测**：每台节点拥有独立的出站列表、可拖拽排序分流规则（内置 AI 域名走 SOCKS5、国内直连、广告屏蔽模板与 CodeMirror 6 JSON 高级模式）、节点本机 `-test` 预检、回环出站连通性实测，以及由节点本机发起的 TLS 1.3 / H2 REALITY 目标批量扫描。
- **`nftables` 原子防火墙与防锁死回滚**：仅操作独立表 `table inet xmb`（SSH 保底组 + 入站/转发端口自动联动组 + 自定义规则组），支持一键导入并接管 UFW 现有放行规则，提供行级 Diff 预览与 60 秒超时/断连自动回滚防锁死保护。
- **跨节点全局用户与订阅自动展开**：单个用户持有统一凭证与 `SubID`，可挂载任意多台落地入站；`GET /s/:subId` 订阅接口在输出直连落地链接的同时，自动展开关联中转端口生成 `<中转名> → <落地名>` 链接，跨节点合并流量配额、到期时间与全局 `limitIp` 限制。
- **实时告警流与 `⌘K` 命令面板**：通过单条 WebSocket 实时推送节点离线、配置同步失败、节点月额度 80%/95%/100%、转发配额与连续探测失败、客户端临期告警；全局 `⌘K` 面板支持搜节点、搜用户及一键新增节点、新增转发、热重启节点 Xray。

## 支持平台

- **仅支持 Linux `amd64`（x86_64），操作系统仅支持 Debian / Ubuntu**。
- 不支持其他架构、其他发行版、Windows 或 Docker 部署，安装脚本在非目标环境会直接退出。

## 快速开始

### 1. 安装或升级主控面板

正式稳定版与开发版（`dev-latest`）安装包均附带 `.sha256` 校验文件，校验通过后才会替换程序并执行数据库迁移：

```bash
# 安装 / 升级最新正式稳定版
bash <(curl -Ls https://raw.githubusercontent.com/whjacksonli/xmb/main/install.sh)

# 安装 / 升级主分支开发版（dev-latest）
bash <(curl -Ls https://raw.githubusercontent.com/whjacksonli/xmb/main/install.sh) dev

# 无人值守安装（兼容旧 XUI_NONINTERACTIVE=1）
XMB_NONINTERACTIVE=1 bash <(curl -Ls https://raw.githubusercontent.com/whjacksonli/xmb/main/install.sh)
```

安装完成后可执行 `xmb` 打开终端管理菜单；全新安装的随机管理员凭据保存在 `/etc/xmb/install-result.env`。旧版 `/etc/x-ui` 与 `x-ui.service` 会在安装或升级时自动迁移至 `/etc/xmb/xmb.db` 并清理旧服务。

### 2. 接入 `xmb-agent` 被控节点

1. 登录主控面板（强烈建议先在「系统设置 → 面板与网络」配置域名与 TLS 证书）。
2. 进入「节点 → 新增节点」（或按 `⌘K` 选择「新增被控节点」），填写名称、对外连接地址（可留空由 Agent 握手自动回填）、地区代码与月流量配额，点击保存。
3. 复制弹出的一键安装命令，在目标 Debian / Ubuntu 服务器上以 `root` 执行：

```bash
curl -fsSL https://raw.githubusercontent.com/whjacksonli/xmb/main/install-agent.sh | sudo bash -s -- \
  --master 'wss://panel.example.com:2053/xmb-agent/ws' \
  --token 'xmbt_...' \
  --pin '<SHA256_BASE64>'
```

节点上线后即可进入节点详情配置入站、出站分流与 `nftables` 防火墙，或在「节点图」画布拖线建立中转转发，并在「用户」页勾选挂载、复制聚合订阅链接。

## 存储配置

默认使用 SQLite（`/etc/xmb/xmb.db`）。如需切换 PostgreSQL，设置环境变量（首选 `XMB_*`，同时保留旧 `XUI_*` 完整回退；若两者同时设置，以 `XMB_*` 为准）：

```bash
XMB_DB_TYPE=postgres
XMB_DB_DSN=postgres://xui:password@127.0.0.1:5432/xui?sslmode=disable
```

## 文档与本地开发

- [v2 产品规划与决策记录](design/v2/PLAN.md)
- [v2 界面设计规范](design/v2/UI.md)
- [v2 技术设计与分期清单](design/v2/P0.md)
- [后端架构与请求生命周期](design/architecture.md)
- [v1 集群架构归档](CLUSTER_DESIGN.md)
- [历史升级记录归档](design/archive/UPGRADE_PROGRESS.md)
- [AI 协作与开发规范](AGENTS.md)

本地构建与静态检查（完整测试套件由 GitHub Actions CI 执行）：

```bash
cd frontend && npm ci && npm run lint && npm run typecheck && npm test && npm run build
cd .. && go run ./tools/openapigen && gofmt -s -l . && go vet ./... && go build ./...
```

## 许可证

本项目基于 GPL-3.0 许可证开源。Xray-core 及其他第三方依赖遵循其各自许可证。
