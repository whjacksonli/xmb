# XMB 下一版（v2）交接入口

> 更新：2026-12-02。v1.1 小修计划已经并入 v2 重构，不单独发版。

## 一、项目状态与硬性约束

- **本地路径**：`/Users/wl/Documents/xmb`。严禁读取或修改旧目录 `/Users/wl/Desktop/ai修图/3x-ui-lite`。
- **远程仓库**：`https://github.com/whjacksonli/xmb`。`main`、`v1.0.0`、`dev-latest` 都已发布，CI 全绿。
- **AI 协作规则**：以根目录 [AGENTS.md](./AGENTS.md) 为准，Gemini / Antigravity 会自动加载；`CLAUDE.md` 和 `GEMINI.md` 只是指向它的入口。

## 二、v2 设计文档（必读，按顺序）

1. [design/v2/PLAN.md](./design/v2/PLAN.md)：产品定位、功能模块、**决策记录**
2. [design/v2/UI.md](./design/v2/UI.md)：新面板设计（视觉参考 Komari，不做探针功能）
3. [design/v2/P0.md](./design/v2/P0.md)：技术设计，包括删除清单、数据模型、Agent 协议 v2、防火墙、前端骨架、分期任务和验收标准

## 三、v1 已登记的需求在 v2 中的位置

| v1 需求 | v2 中的位置 |
|---|---|
| #1 按节点独立配置出站与分流路由（如 SOCKS5 AI 分流） | PLAN M2 / P0 3.3、5.1 / P2 |
| #2 REALITY 目标扫描改由远端节点本机执行 | PLAN M3 / P0 4.2 `scan_reality` / P2 |

## 四、开工状态

- **P1 已全部完成**（2026-12-03）：遗留模块分批清理、Agent 协议 v2（移除探针指标）、主控本机节点化（`mode = local`）与 `nodes` 扩列、仅保留简体中文翻译、Tailwind CSS v4 + Radix UI 毛玻璃新面板（含登录/2FA、总览、节点与入站编排、用户与订阅、设置）均已落地并通过 GitHub Actions CI。
- **P2 已全部完成**（2026-12-03）：共享 `internal/realityscan` 与 `internal/xrayprobe` 包、Agent 侧 `test_config` / `test_outbound` / `scan_reality` / `tail_log` 四个 P2 RPC、`node_xray_settings` 表与 `BuildNodeXrayConfig` 系统前置保护规则注入（`api` 与 `fwd-*`）、前端节点详情 7 标签页工作台（分步入站抽屉、按节点出站与可拖拽分流规则编排 + 内置模板 + CodeMirror 6 JSON 高级模式、节点视角 REALITY 扫描、实时日志与远程 Xray 升级）均已落地并通过本地全套门禁。
- **P3 已全部完成**（2026-12-07）：共享 `internal/nftfw/` 包（`table inet xmb` 规则集生成、`nft -c -f` 预检与原子应用、60 秒防锁死超时/断连自动回滚、开机持久化恢复、UFW 规则导入接管）、`firewall_rules` 表与节点级三组规则 API、前端防火墙标签页（保底/自动/自定义三组开关、UFW 接管横幅、行级 Diff 对比、60 秒确认倒计时横幅）及旧版 `service/firewall` UFW 模块清理均已完成并通过本地全套门禁。
- **P4 已全部完成**（2026-12-07）：`forwards` 表与 `/panel/api/forwards/*` 增删改查及批量迁移/续期/清零接口、中转与入站双向端口冲突检查、Xray `tunnel` 入站（`fwd-<id>`）热更新与 `fwd-* → direct` 路由同步、防火墙自动规则联动放行转发监听端口、`fwd-<id>` 流量计入转发规则与中转节点周期流量 + 每分钟 `forward_quota_job` 超额/到期自动停用与恢复、Agent 30 秒三次握手取中位数 TCPing `probe` 上报 + 主控 20 点环形缓冲与 WebSocket 实时推送、订阅与用户分享弹窗自动展开 `<中转名> → <落地名>` 链接、前端 React Flow 拓扑画布（拖线建转发、发光流光曲线、悬停高亮、延迟/流量切换、线路与节点侧边抽屉、保存 `topo_x`/`topo_y`）、转发汇总页及节点详情转发标签页均已落地。
- **P5 已全部完成**（2026-12-07）：节点月度配额定时巡检 `node_quota_job`（5 分钟）与按重置日自动清零恢复任务 `node_period_reset_job`（每日 00:05 + 启动补跑）、`quota_action`（`alert` / `disable` 超额暂停该节点入站与转发及订阅展开，续期/调额/重置自动恢复）及手动重置周期流量接口、主控实时状态告警流 `GET /panel/api/alerts` 与 WebSocket `alerts` 推送（覆盖节点离线、同步失败、月额度 80%/95%/100%、转发额度 90% 与临期、客户端 3 天内到期、线路连续 3 次探测失败）、总览页只读发光贝塞尔曲线迷你拓扑缩略图、`⌘K` 全局命令面板（搜节点、搜用户、键盘上下键导航、新增节点/转发/用户与一键热重启节点 Xray）、面板版本号升至 `2.0.0`、`README.md` 与 `media/` v2 实机面板截图更新均已完成并通过本地全套门禁。
- **下一步**：推送至远端等待 GitHub Actions CI 全绿，确认后打标签发布 `v2.0.0`。

## 五、执行方式

按 P0 第 8 节的分期顺序执行，每期结束都要满足 AGENTS.md 里的完成标准，然后发 `v2.0.0-alpha.N`。新需求先追加到 PLAN.md 的决策记录，再动代码。
