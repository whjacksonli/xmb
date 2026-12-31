# XMB v2 规划：集群代理控制台（视觉参考 Komari）

> [!NOTE]
> 本文是 v2 的产品规划和决策记录。技术设计见 [P0.md](./P0.md)，面板设计见 [UI.md](./UI.md)。现在的 `v1.0.0` 是 3x-ui 底座加多节点能力；v2 的定位是**以节点和线路为中心的代理集群控制台**，只在视觉上参考 Komari 探针，**不做探针监控功能**。主控机复杂一点没关系，被控节点上依然只跑轻量 `xmb-agent` + Xray。

![参考风格：节点拓扑与线路](./assets/topology-reference.jpg)

## 一、产品定位变化

| 维度 | v1（3x-ui 延续） | v2（目标） |
|---|---|---|
| 核心对象 | 入站，用户挂在入站下面 | **节点**（落地 / 中转）和**线路**（节点之间的 tunnel） |
| 首页 | 入站列表 | **总览**：KPI 卡片、节点卡片墙、代理状态 |
| 节点之间的关系 | 没有 | **拓扑画布**：可视化连线配置 Xray tunnel，线上显示延迟 |
| 节点配置 | 入站可以按节点配；出站、路由固定写死 | 每个节点独立管理入站、出站与分流、防火墙、REALITY 探测 |
| UI 风格 | Ant Design 默认后台风 | 参考 Komari：深色、毛玻璃卡片、国旗 / ASN / 状态点、发光曲线 |

## 二、信息架构（新前端）

```mermaid
flowchart LR
  A["总览 Dashboard"] --> B["拓扑 Topology"]
  A --> C["节点详情"]
  C --> C2["入站"]
  C --> C3["出站与分流"]
  C --> C4["防火墙"]
  C --> C5["REALITY 探测"]
  C --> C6["日志 / Agent"]
  A --> D["用户与订阅"]
  A --> E["系统设置"]
```

1. **总览**：顶部 KPI 卡片（落地在线 x/y、中转机数量与线路数、中转平均延迟、今日流量、在线用户），下面是按地区分组的节点卡片（国旗、名称、ASN/IDC、协议标签、在线状态、Xray 状态、实时网速、流量、同步状态）。
2. **拓扑**：截图那种画布。左列放中转机，右列放落地机，按国家分组；线上显示实时延迟、流量粒子和健康颜色。可以**从中转拖一条线到落地**来创建 tunnel，点线可以编辑或删除。
3. **节点详情**：每个节点一个工作台，标签页见上图。
4. **用户与订阅**：保留现有合并计费、到期、限 IP 和极简订阅；未配置中转前置的落地入站输出直连节点，已配置中转前置的落地入站仅输出「中转 → 落地」节点。
5. **系统设置**：面板、证书、Agent 安装命令、备份。

## 三、功能模块拆解

### M1 节点基础信息（精简，不做探针）
- **不做**：CPU、内存、磁盘、负载、进程和连接数监控、硬件和系统信息、资源历史曲线。
- **只保留代理相关的状态**：在线 / 离线、Xray 运行状态和版本、Agent 版本、配置同步状态（`configRev`）、Xray 统计出的实时速率和累计流量。
- 国家和 ASN：默认手动填写（国旗、地区分组）；可选用主控本地离线库根据 IP 自动识别。
- 节点角色：`landing`（落地）/ `relay`（中转）/ `both`，再加分组和标签。

### M2 单节点入站 / 出站与分流（已登记的需求 #1）
- 入站：v1 已经支持按节点配，交互迁到节点详情页。
- 出站与分流：新增每节点独立的 outbounds、routing 和 DNS，替换 `BuildNodeXrayConfig` 里写死的 direct + blocked。典型场景：AI 域名走本机 SOCKS5，其余直连。
- 下发前在节点侧跑 `xray run -test` 预检；出站连通性测试由节点本机发起。

### M3 REALITY 远端探测（已登记的需求 #2）
- 扫描请求带上 `nodeId`，经 WSS 转给 Agent 在节点本机做 TLS 1.3 / H2 握手。
- 返回节点视角的真实延迟和证书 SAN。也可以批量扫一组候选域名，按延迟排序推荐。

### M4 节点防火墙（新增）【已确认：nftables】
- **后端选 nftables**：Agent 只管理一张自己的表 `table inet xmb`。
  - 写入：每次生成完整的规则文件，用 `nft -f` **原子替换**。
  - 回滚：重新应用上一份规则文件即可。
  - 状态：不需要解析 ufw 的状态，也不碰其他程序的规则。
  - 主控本机复用同一套代码；仓库里旧的 ufw 代码（`internal/web/service/firewall`）删掉。
- **前提**：ufw 或 firewalld 的默认拒绝规则会和我们冲突。在 nftables 里，任何一条链丢弃了数据包都会生效，我们放行也没用。所以 Agent 安装和应用规则时，如果检测到 ufw 正在运行，就提示接管：先把 ufw 已放行的端口导入为自定义规则，再停用 ufw。
- 只支持 Debian/Ubuntu，系统自带 nftables。
- 规则分组统一为三类，且三组端口互斥去重：
  - **保护组**：SSH 端口（及主控面板端口）保底放行，防止把自己锁在外面；已在保护组中的端口不出现在后两组（含 UFW 接管导入时自动过滤）。
  - **自动关联组**：入站端口和中转转发端口实时放行；可以给某个落地入站勾选「仅允许中转访问」，勾选后只放行关联中转节点的 IP。
  - **自定义组**：端口、IP 段、协议，可以放行或拒绝；已在保护组或自动关联组中的端口禁止在自定义组再次添加或操作。
- 防锁死机制：应用后进入 60 秒确认窗口，Agent 在窗口内没收到主控确认就自动回滚。
- 页面上显示「期望规则」和「节点实际规则」的 diff。

### M5 节点间 Xray Tunnel 转发（新增，核心）【已确认】
中转节点只做**端口转发**，使用 Xray 的 `tunnel` 入站（就是原来的 `dokodemo-door`）。代理协议和出站分流都在落地节点上配置。

```mermaid
flowchart LR
  U["用户客户端 (使用落地入站的协议参数)"] -->|"连接 中转IP:转发端口"| R["中转节点 tunnel 入站 (端口转发)"]
  R -->|"原样转发 TCP/UDP"| L["落地节点入站 (VLESS / XHTTP / SS 等, 自行配置)"]
  L -->|"落地出站 / 分流 (如 AI 走 SOCKS5)"| I["互联网"]
```

- 一条线路（`links`）的字段：中转节点、中转监听端口、目标落地节点、目标落地入站（也就是目标地址和端口）、网络类型（tcp / udp / tcp,udp）、启用状态、测得的延迟和丢包。
- 在拓扑画布上从中转拖线到落地的某个入站，主控就在中转节点生成对应的 `tunnel` 入站，并自动分配或手动指定端口。中转侧不需要任何凭据。
- 落地入站正常配置（VLESS/XHTTP/REALITY/SS…），协议参数不变。REALITY 经过端口转发后可以正常工作，因为 SNI 和握手都发生在客户端和落地节点之间。
- 落地节点有完整的出站与分流（M2）。
- **流量统计口径**【已确认：按端口计】：每个节点独立计算，中转流量的入站和出站都计入。
  - 端口级（中转）：每个转发端口是一个独立的 `tunnel` 入站，有自己的 tag，Xray 原生就能统计它的上下行流量。转发端口带「备注 / 归属用户」字段，可选设流量额度和到期时间，超了就停用这个端口。不同用户用不同端口，最清晰，代码也最简单。
  - 节点级：每个节点有上行、下行、合计流量，以及月额度和重置日（已确认需要）。接近额度时告警，超额后可选自动停用节点上的入站。
  - 用户级（落地）：沿用现有逻辑，按落地入站里的客户端统计。
- 线路健康：中转 Agent 定时对目标落地端口做 TCPing，上报延迟和丢包，用来给拓扑线着色。
- 后续可选：多跳（中转 → 中转 → 落地）、一个转发端口对应多个落地做负载或故障切换。

### M6 用户与订阅（保留并精简）
- 保留合并计费、到期、全局 `limitIp`、`/s/:subId` 订阅（只保留 Base64 URI 格式）。
- 订阅里按中转前置替换落地线路：当落地入站已配置中转前置时，订阅与节点分享导出仅输出 `中转IP:转发端口` 版本（命名形如 `RFC → JP-20`，协议参数沿用落地入站），自动去除直连落地配置；未配置中转前置的落地入站输出直连配置。

## 四、前端重设计方案

- **视觉**：深色主题、毛玻璃卡片（半透明背景、细边框、柔和阴影）、国旗、状态点、等宽数字、按延迟着色（绿 < 50ms，黄 < 100ms，红更高）。
- **技术**：
  - 继续用 React 19 + Vite + TS。
  - 拓扑画布用 **React Flow（@xyflow/react）**，自定义节点卡片和发光贝塞尔曲线边。
  - 图表用 ECharts 或 Recharts。
  - 实时数据走现有 WebSocket 推送。
- **组件库**：已放开 Ant Design 约束。建议用 Tailwind CSS + Radix 系列（shadcn/ui），更容易做出毛玻璃和发光这类定制风格。整个前端重写，不在旧页面上修补。

## 五、分期路线

| 期 | 内容 | 产出 |
|---|---|---|
| P0 | 定方向：确认第六节的问题、裁剪 3x-ui 包袱、数据模型设计 | 设计文档 v2 |
| P1 | 新前端骨架、设计系统、总览、节点列表；裁剪 3x-ui 遗留功能 | 新面板跑起来 |
| P2 | 节点详情：入站迁移、出站与分流（#1）、REALITY 远端探测（#2） | 单节点能完整管理 |
| P3 | 节点防火墙（nftables/ufw、防锁死回滚、diff） | 安全闭环 |
| P4 | 线路模型、中转 tunnel 入站自动生成、TCPing 线路探测、拓扑画布拖拽连线 | 截图效果落地 |
| P5 | 订阅按线路展开、负载均衡与多跳、告警（离线、高延迟、到期） | 体验打磨 |

## 六、决策记录

### 已确认（2026-12-02）
- ✅ 砍掉：Telegram Bot、邮件、Clash/JSON 订阅、原版多面板节点模式（mTLS 节点）。
- ✅ 前端只参考 Komari 的风格，不照抄；放开 “只能用 Ant Design” 的约束（需要同步修改 `CLAUDE.md` / `frontend/CLAUDE.md`）。
- ✅ 主控本机保留代理流量功能，在拓扑里作为一个普通节点出现。
- ✅ 节点之间用 Xray `tunnel` 入站做端口转发；落地节点自己配置入站协议，并且需要支持出站分流。
- ✅ 流量统计：每个节点独立计算，中转流量的入站和出站都算。中转按**转发端口**计量，一个用户一个端口，端口可以设额度和到期。
- ✅ 节点月流量额度、重置日和告警：需要。
- ✅ 不做公开状态页，面板全部需要登录。
- ✅ 节点系统只支持 Debian/Ubuntu，防火墙只用 nftables（专用表、原子替换），停用并接管 ufw。

- ✅ 砍掉 LDAP、MTProto、WireGuard 入站；Xray 出站里的 WireGuard 保留（用于 WARP 分流）。
- ✅ UI 细节：默认浅色可切深色、只用顶部导航、不用 3D 地球、只做中文、延迟和丢包只在中转线路上显示。
- ✅ 只借鉴 Komari 的视觉风格，**不做任何探针监控功能**（2026-12-02 补充）。
- ✅ 已实地看过 Komari 站点，新面板 UI 设计见 [xmb_v2_ui_design.md](./UI.md)。

- ✅ 主控本机建成一条 `mode = local` 的节点记录，所有按节点的功能只写一套（见 [P0.md](./P0.md) 3.1）。
- ✅ 一并删除：NordVPN 集成（WARP 保留）、`docs/` 上游文档站（`architecture.md` 移到 `design/`）、`deploy/` 云市场部署、前端 Storybook。

### 已确认（2026-12-08 实机测试补充）
- ✅ 保留节点「落地（`landing`）/ 中转（`relay`）/ 混合（`both`）」三态角色，仅修复表单在实时推送刷新时的状态跳回问题。
- ✅ 节点（含主控本机与 `xmb-agent`）自动识别本机 SSH 监听端口作为防火墙 SSH 保底默认端口（用户未手动改过时自动同步）。
- ✅ VPS 主控端全面去 `x-ui` / `3x-ui` 命名，统一改为 `xmb`：终端唤醒与 CLI 命令 `xmb`、systemd 服务 `xmb.service`、安装目录 `/usr/local/xmb`、数据目录 `/etc/xmb/xmb.db`、日志目录 `/var/log/xmb`、环境文件 `/etc/default/xmb`、发布包 `xmb-linux-amd64.tar.gz`，并在 `install.sh` / `update.sh` 中自动迁移旧 `/etc/x-ui` 数据并停用清理旧 `x-ui` 服务。
- ✅ 订阅与节点分享导出：当落地入站已配置中转前置时，仅输出「中转 → 落地」配置，自动去除对应的直连落地配置（v2.0.1 测试确认）。
- ✅ 防火墙三组命名与端口互斥：统一命名为「保护组 / 自动关联组 / 自定义组」；保护组端口不出现在后两组（含 UFW 接管导入自动过滤），已在保护组或自动关联组中的端口禁止在自定义组再次添加或操作（v2.0.1 测试确认）。
- ✅ 用户与入站默认值调整：新增全局订阅用户允许不挂载任何节点入站直接创建（后续按需挂载）；新建入站表单「流量嗅探 Sniffing」默认关闭（v2.0.1 测试确认）。

### 已确认（2026-12-09 v2.0.2 测试补充）
- ✅ 新增被控节点时「对外连接地址」允许留空：创建时跳过地址校验，Agent 首次握手时用远端出口 IP 回填 `address` 与 `public_host`；填写了才做格式校验。
- ✅ 被控端（`xmb-agent`）随主控自动升级：
  - **版本比对**：Agent 握手上报 `agentVersion`，与主控自身版本（正式版 `vX.Y.Z`）不一致且低于主控时视为「待升级」；主控为开发版（`dev+<commit>`）时不自动升级，避免拉到与主控不一致的滚动构建。
  - **新增 RPC `upgrade_agent`**：参照 `upgrade_xray`，从 GitHub Release 下载与主控**同版本**的 `xmb-agent-linux-amd64.tar.gz`，校验同目录 `.sha256` 后只替换 `/usr/local/xmb-agent/xmb-agent` 二进制（不动 Xray 与 geo 数据，Xray 版本仍由「远程 Xray 升级」单独管理）；替换前先执行新二进制 `-version` 自检，旧版保留为 `xmb-agent.bak`。
  - **重启**：Agent 回复主控后优雅退出，由 `xmb-agent.service`（`Restart=always`）拉起新版本。
  - **失败回滚**：升级标记写入 `/etc/xmb-agent/upgrade.json`；新版启动后 3 分钟内未能与主控建立稳定会话，或连续 3 次启动都未确认成功，则自动恢复 `xmb-agent.bak` 并重启，回滚原因在下次握手时上报给主控显示。
  - **触发方式**：设置里新增「自动升级被控端」开关（`agentAutoUpgrade`，默认开），开启时 Agent 握手发现版本落后即自动下发；同一目标版本失败后不再自动重试，节点详情保留「升级 Agent」手动按钮与升级状态显示。
  - **协议兼容**：主控接受 `[MinCompatibleProtocolVersion, ProtocolVersion]` 区间内的 Agent 协议版本；`upgrade_agent` 的请求/响应格式视为长期稳定接口，后续协议升级不得破坏，保证旧 Agent 总能收到升级指令。
  - **过渡**：`v2.0.2` 及更早的 Agent 没有 `upgrade_agent`，主控收到 `unsupported method` 时标记为「需手动重装」，升级到 `v2.0.3` 需在被控 VPS 上手动重跑一次 `install-agent.sh`；之后即可自动跟随。
- **节点图命名与混合节点展示去重**（2026-12-09，v2.0.3 测试记录 2.0.3-1）：
  - 原「拓扑 / 中转与落地拓扑画布 / 迷你拓扑」在导航、页面标题、命令面板与跳转入口中统一改名为 **「节点图」**（路由 `/topology` 保持不变）。
  - 混合角色节点（`role = both`，既是线路机又是落地机）在节点图与总览节点图概览中仅在线路机（左侧中转入口）列显示，不在右侧落地列重复展示（仅当某节点被现有转发规则实际指向为落地目标时，才作为连线终点出现在右侧）。

### 已确认（2026-12-09 v2.0.4 测试补充：多跳中转、去角色化与节点图分层）
- ✅ **取消功能性的「落地 / 中转 / 混合」节点角色限制**（取代 2026-12-08 保留三态角色的决定与 2026-12-09 两列去重临时方案）：
  - 所有节点平等，任何节点均可创建入站、均可创建转发，前端表单与画布不再按 `role` 过滤节点或强分左右列。
  - 数据库保留旧 `role` 列不删除（遵循 v2 不删列原则），但业务层与 UI 停止使用其作为功能限制；视觉分类改由地区与分组/标签承担。
- ✅ **转发目标扩展为三类，支持任意多跳中转**：
  1. `关联节点入站`（单跳：`A → B:inbound`）
  2. `关联已有转发规则`（多跳：`A → B:fwd-X`，目标地址自动解析为 `B` 的对外地址与 `fwd-X` 的监听端口，同时链式追溯至最终落地入站）
  3. `自定义外部目标`（面板外 `host:port`）
  - 创建/编辑转发规则时必须执行**防环校验**（禁止 `A → B → A` 等环形转发），并在上游被删除或停用时给出明确处理/告警。
- ✅ **节点图改为按实际转发链路自动分层的有向无环图（DAG）**：
  - 每台节点在画布上**只出现 1 张卡片**（左侧入触点接收转发，右侧出触点发起转发），彻底消除节点重复。
  - 按实际转发拓扑自动从左到右分列：**入口列 → 中继列（按跳数自动展开多列）→ 终点落地列**；无任何转发连线的纯直连节点归入独立直连区；既直出又参与转发的节点仅展示 1 张卡片并以徽章标明入站/转发数。
- ✅ **订阅导出边界（多跳 + 可选保留直连）**：
  - 默认策略：存在转发链路时，仅导出**链路最前端入口**（例如 `GM HK → Akari HK → Akari TW`，底层取最末端落地入站的协议与鉴权参数，地址端口替换为最前端入口），自动隐藏中间跳与末端直连。
  - 例外放行：为入站与转发各自提供轻量的「在订阅中强制保留本项」开关（默认关闭），满足部分节点「既中转又直出」的按需导出需求。

### 已确认（2026-12-10 自定义前置机与订阅增强）
- ✅ **自定义前置机（`nodes.mode = "external"`）**：
  - 支持在面板手动登记不安装任何软件的前置机（名称、地区/国旗、必填对外连接地址、备注）；不生成令牌与安装命令，不生成任何转发配置，主控**绝不连接或探测**前置机。
  - 前置机在节点卡片与节点图中以虚线边框 +「前置机」徽章展示；节点详情仅保留「概览」与「转发」标签页，禁止创建入站、防火墙、REALITY 扫描等受控操作，不触发离线/同步/Xray/配额告警。
  - 支持以前置机为源创建转发并参与任意多跳嵌套（如 `前置A → 前置B → 跳板 → 落地 / 外部目标`）；支持手动填写目标地址（`target_host_custom = true`，如内网互通 IP，不被目标节点对外地址更新覆盖）；链路详情展示下游首个受控跳板转发或末端落地入站的统计流量作为参考。
- ✅ **自定义外部目标附带代理连接配置（写入订阅）**：
  - 转发目标为「自定义外部目标」时，可选配置外部机器的代理连接（`forwards.external_link`，支持像出站一样通过表单配置 SS / VLESS 或直接粘贴 `ss://`、`vless://`、`trojan://`、`vmess://`、`hy2://` 分享链接）。
  - 通过转发「归属用户」控制可见范围（留空 = 所有启用用户）；导出订阅时**绝不修改**原连接配置中的用户名/UUID/密码及加密传输参数，**仅将连接地址与端口替换为链路最前端入口机的对外地址与监听端口**，支持多跳链路追溯到末端外部目标。
- ✅ **自定义订阅名称、统一订阅预览拖拽排序与用户外部链接界面**：
  - 每条转发新增可选「自定义订阅名称」（`forwards.sub_remark`）：填写后以该转发为入口时直接采用自定义名称，留空则按整条链路自动拼接（`前置A → 跳板 → 落地`）。
  - 升级用户「订阅 / 分享」弹窗为后端同源的实时订阅预览列表（`GET /panel/api/clients/:id/subPreview`），统一覆盖直连入站（`ib:<id>`）、转发链路（`fwd:<id>`）与用户自定义外部链接（`ext:<id>`），支持上下拖拽保存用户级顺序（`clients.sub_item_order`）并支持一键同步为全局默认排序（`inbounds.sub_sort_index` / `forwards.sub_sort_index`）。
  - 在用户编辑 / 订阅弹窗中补齐后端已有 `client_external_links` 的增删改前端入口。

### 已确认（2026-12-11 v2.0.6 测试补充：入站协议传输增强与订阅对外基址）
- ✅ **REALITY 与 TLS 客户端浏览器指纹模拟（uTLS Fingerprint）**：
  - 入站编辑抽屉在 REALITY 与 TLS 安全模式下提供 uTLS 浏览器指纹选择（`chrome`、`safari`、`firefox`、`ios`、`android`、`edge`、`360`、`qq`、`random`、`randomized`、`randomizednoalpn` 等），写入 `realitySettings.settings.fingerprint` / `tlsSettings.settings.fingerprint` 并在订阅链接中透传 `fp`。
- ✅ **Hysteria2 关键传输参数、防火墙 UDP Hop 自动重定向与被控端证书路径支持**：
  - Hysteria2 传输配置补齐端口跳跃（UDP Hop 开关、`ports`、`interval`）、拥塞控制（`bbr` + `bbrProfile`、`reno`、`brutal` / `force-brutal` + 上下行带宽）与可选 Salamander UDP 混淆（`finalmask.udp`），订阅同步透传 `mport`、`obfs` / `obfs-password` 与 `fm`。
  - 节点防火墙「自动关联组」识别启用状态的 Hysteria2 入站 `udpHop.ports`，在 `table inet xmb` 内自动生成 `chain prerouting` UDP 端口段 `redirect to :<入站主端口>` 与 `chain input` UDP 放行；防火墙保护组/自动关联组与自定义组的端口互斥升级为按协议（TCP / UDP）匹配，避免跨协议端口误冲突。
  - 被控端 Hysteria2 TLS 证书沿用节点本机证书/私钥路径 + SNI（及可选 `pinSHA256` / `vcn`）手工配置方式，不增加自签证书下发与 `insecure=1` 开关。
- ✅ **XHTTP（含上下行分离 `downloadSettings`）与 HTTPUpgrade 传输配置补齐**：
  - XHTTP 传输表单补齐传输模式（`mode`）、核心的上下行分离（独立下载通道 `downloadSettings`：支持快捷带入已有 XHTTP 入站或手动配置 `address`、`port`、`path`、`host`、`security: none|tls|reality` 及对应安全参数），并在折叠的「高级传输选项」中提供 `xPaddingBytes`、`xPaddingObfsMode`、`uplinkHTTPMethod`、自定义 `headers`、`sessionID`/`seq` 位置、`noGRPCHeader`/`noSSEHeader` 与 `xmux`。
  - HTTPUpgrade 拆分为独立传输状态，补齐 `acceptProxyProtocol` 与自定义请求头 `headers`。
- ✅ **订阅对外访问支持省略端口与自定义订阅基址（适配 CF 小黄云 + Origin Rules / 反代）**：
  - 系统设置暴露 `subPath`（订阅路径前缀，默认 `s`），并新增 `subNoPort`（订阅地址省略端口开关，默认 `false`）与 `subURI`（自定义对外订阅基址，可选）；`/panel/api/setting/defaultSettings` 同步下发，前端复制订阅地址与订阅预览二维码统一按此配置生成。

### 已确认（2026-12-11 v2.0.7 测试补充：面板在 CDN / 反代后时的 Agent 接入）
背景：面板套 CF 小黄云 + Origin Rules 后，安装命令里的 Agent WSS 地址强制带面板监听端口，且 `--pin` 是源站证书指纹，与 CF 边缘证书不符，节点无法连接主控（测试记录 2.0.7-1）。

- ✅ **统一「面板对外地址」**：
  - 系统设置新增 `publicBaseURL`（面板对外地址，形如 `https://xmb.example.com`，只含协议、主机和可选端口，可不带端口；默认空）。
  - 订阅地址优先级：`subURI` > `publicBaseURL` + `subPath` > 现有「域名 + 端口 / `subNoPort`」逻辑；已填 `subURI` 的用户行为不变。
  - Agent 接入地址在「经 CDN / 反代」模式下使用 `publicBaseURL` + 面板 `basePath` + Agent 路径 + `/ws`（`https` 自动转 `wss`，`http` 转 `ws`）。
- ✅ **Agent 接入模式二选一**：设置新增 `agentConnectMode`（默认 `direct`，保持现状兼容）：
  - `direct`（直连源站）：地址为「主机 + 面板监听端口」，安装命令带 `--pin`（源站证书指纹）。新增可选 `agentDirectHost`（灰云域名或主控 IP），填了就用它替代面板域名生成直连地址，方便面板走 CDN、Agent 绕过 CDN。
  - `cdn`（经 CDN / 反代）：使用 `publicBaseURL` 生成地址（不带面板端口），安装命令**不生成 `--pin`**，Agent 走系统 CA 校验边缘证书；`publicBaseURL` 为空时禁止保存该模式并提示先填写。
  - **Cloudflare 检测提示**：访问面板的请求带 `CF-Ray` 或 `CF-Connecting-IP` 时，「新增被控节点 / 查看重装命令」弹窗显示「检测到面板在 Cloudflare 后面」，说明两种模式的取舍（直连保留指纹防护、CDN 隐藏主控 IP），并可一键跳到设置。
  - 安装命令弹窗同时展示当前生成的 WSS 地址与是否带 pin，便于核对。
- ✅ **`install-agent.sh` 支持显式清除指纹**：
  - 新增 `--no-pin`（等价 `--pin none`），写入 `certSha256: ""`，重装时不再沿用旧 `agent.json` 里的 pin；`--master` 有传入时一律以新值为准。
  - `cdn` 模式生成的安装命令自动带 `--no-pin`，保证已装过的节点重装后能切到系统 CA 校验。
- ✅ **CDN 后的真实来源 IP**：
  - 设置新增 `trustCloudflare`（默认 `false`）。开启后，仅当 TCP 来源地址落在内置的 Cloudflare 官方 IPv4 / IPv6 网段内时，才从 `CF-Connecting-IP` 读取真实 IP；来源不是 CF 时忽略该请求头，防止伪造。
  - 统一作用于 `getRemoteIp`：Agent 会话来源 IP（节点 `remote_ip` 与「对外连接地址留空自动回填」）、登录限流与审计等。
  - CF 网段列表随版本内置，不在运行时联网拉取。
- ✅ **Agent 多地址备用与在线切换**：
  - `agent.json` 新增 `fallbacks: [{ "masterUrl": "...", "certSha256": "..." }]`，每个地址各自决定是否启用 pin；`install-agent.sh` 新增可重复的 `--fallback-master <url>` 与配套 `--fallback-pin <pin>` / `--fallback-no-pin`。
  - 连接策略：主地址连续失败 3 次后按顺序切到备用地址；连上备用地址后每 10 分钟尝试一次回切主地址。当前使用的地址随握手上报，节点详情显示。
  - 主控在「直连 + CDN」都配置时，安装命令默认主地址用 `agentConnectMode` 选定的方式，另一种作为备用一并生成。
  - 新增 RPC `update_master_endpoints`：已在线的 Agent 可由主控下发新的主 / 备地址与 pin，Agent 先用新配置试连成功后再写回 `agent.json`，失败则保留旧配置，便于不重装就从直连迁移到 CDN（或反过来）。旧版 Agent 返回 `unsupported method` 时标记为「需重装」。
- ✅ **兼容与默认值**：以上设置项都是新增键值，默认值保持 v2.0.7 现有行为；已安装节点不受影响，只有切换模式时才需要重装或经 `update_master_endpoints` 下发。新增设置与安装信息结构体按规则加入 `tools/openapigen` 的 `StructAllow` 并重新生成前端类型。

### 已确认（2026-12-11 v2.0.8 测试补充：Ed25519 + X25519 类 SSH 端到端加密握手与直连 Host 放行）
背景：使用 90 天 ACME 证书时，基于叶子证书 `sha256(cert.Raw)` 的 `--pin` 会在每次续期时失效导致所有直连节点断线；且用户希望 Agent 对主控的身份校验与链路加密类似 SSH 握手（独立 Ed25519 主机密钥 + 临时 X25519 密钥协商），完全不依赖证书、域名或 CDN，同时防冒充与防中转窃听；另外排查发现设置 `webDomain` 时 `DomainValidatorMiddleware` 会拦截 `agentDirectHost` 返回 403（测试记录 2.0.8-1、2.0.8-2）。

- ✅ **主控持久化 Ed25519 主机密钥 + 临时 X25519 端到端会话加密（类 SSH 完整握手，取代叶子证书 `--pin`）**：
  - **密钥生成与持久化**：主控首次启动自动生成一对持久化的 Ed25519 主机密钥（私钥存数据库设置项或受保护密钥文件，公钥可展示/复制），与 TLS 证书完全解耦，90 天证书续期、换域名、套 Cloudflare 小黄云或反代均不影响主控身份。
  - **类 SSH 完整握手与端到端帧加密**（全部使用 Go 标准库 `crypto/ecdh`、`crypto/ed25519`、`crypto/aes`、`crypto/cipher`、`crypto/hkdf`、`crypto/sha256`，零外部依赖，每连接内存开销仅数 KB）：
    1. WebSocket 建连后，Agent 生成临时 **X25519** 密钥对与 32 字节随机 `clientNonce`，发给主控；
    2. 主控生成临时 **X25519** 密钥对与 32 字节随机 `serverNonce`，使用持久化 **Ed25519 私钥**对完整握手摘要（`"xmb-master-e2e-v1" || clientEphemeralPub || serverEphemeralPub || clientNonce || serverNonce || tokenHash`）签名并返回；
    3. Agent 使用本地 `--master-key` 验签，未通过立即断连并拒绝一切指令；
    4. 双方基于 X25519 共享密钥 + 握手摘要经 HKDF-SHA256 派生出双向独立的 **AES-256-GCM** 会话密钥（上行/下行密钥分离，配合单调递增序号作 nonce 防重放），握手后的所有控制面帧（心跳、Xray 配置、密钥、防火墙规则、远程升级等）均在应用层端到端加密传输，具备前向保密。
  - **安装与配置参数**：`agent.json` 新增 `masterKey`（Base64/Hex 编码的 Ed25519 公钥）与按地址可选的 `insecureSkipTlsVerify`（仅在配置了 `masterKey` 时允许开启，用于直连无匹配证书的灰云域名或 IP）；`install-agent.sh` 新增 `--master-key <pubkey>` 与 `--insecure-tls`，旧 `--pin` 参数与旧明文 WebSocket 帧协议保留向后兼容，确保已上线旧版 Agent 平滑过渡升级。
  - **TLS 策略与安全效果**：
    - 经 CDN / 反代或直连无证书灰云域名 / IP：无论外层是否经过 Cloudflare 终结 TLS 或跳过 TLS 域名校验，内层 X25519 + Ed25519 + AES-256-GCM 均保证**防主控冒充 + 防篡改 + 防中间人/CDN 窃听 + 前向保密**。
  - **在线切换**：`update_master_endpoints` 同步支持下发 `masterKey` 与 `insecureSkipTlsVerify`，支持现有在线节点一键从旧 `--pin` 切换到 Ed25519 + X25519 加密握手，无需逐台重装。
- ✅ **修复 `DomainValidatorMiddleware` 拦截 `agentDirectHost` 导致 403**：
  - 当系统设置了 `webDomain` 时，`DomainValidatorMiddleware` 在 Agent WebSocket 路径上必须放行已配置的 `agentDirectHost`（以及 `publicBaseURL` 的主机名），确保面板设置访问域名限制的同时，Agent 通过灰云直连域名或对外地址仍可正常完成 WebSocket 升级。

### 已确认（2026-12-14 v2.0.9 测试补充：节点删除二次确认与级联清理）
- ✅ **删除节点支持二次提醒并一键级联删除关联入站与转发**：
  - 前端删除节点弹窗升级为**两步二次确认**（第一步列出受影响的入站与转发并提示不可恢复，第二步再次确认彻底删除），确认后调用 `POST /panel/api/nodes/del/:id`（携带 `cascade: true`）。
  - 后端 `NodeService.DeleteWithOptions(id, cascade)` 在 `cascade = true` 时，于同一事务内级联清理该节点下的全部入站（含 `client_inbounds` 解绑与 `inbound_fallbacks`）、该节点作为中转的全部转发、指向该节点入站或转发的上游多跳转发，以及该节点的 `node_xray_settings`、`firewall_rules`、流量基线与 IP 记录；事务提交后自动热删除受影响上游中转节点的 `fwd-*` tunnel 入站并广播刷新；默认 `cascade = false` 仍保留原安全拦截，防止误调用直接删库。
  - 同步优化：对低于 `2.0.9` 的旧版在线 Agent 下发含 `masterKey` + `insecureSkipTlsVerify` 的接入地址时，直接提示先升级 Agent 至 `2.0.9+`，避免回退旧版逻辑报 `x509` 域名不匹配。

### 已确认（2026-12-15 v2.0.10 代码审查优化补充）
- ✅ **默认 GitHub 仓库地址统一为 `whjacksonli/xmb`**：
  - 安装脚本（`install.sh`、`install-agent.sh`、`update.sh`、`xmb.sh`）、主控更新检查与自更新（`PanelService`）、Agent 远程自升级（`AgentUpgrader`）、节点安装命令生成及文档统一默认指向 `whjacksonli/xmb`，同时保留 `XUI_REPO` / `XMB_REPO` 环境变量及 RPC `req.Repo` 覆盖能力；与旧单机项目 `gzjacktang/3x-ui` 的隔离边界说明保持不变。
- ✅ **Agent 远程升级独立轻量二进制包**：
  - 发布构建除完整安装包 `xmb-agent-linux-amd64.tar.gz`（含 Xray 与地理库，供 `install-agent.sh` 首次安装使用）外，新增仅含 `xmb-agent` 单二进制的轻量升级包 `xmb-agent-bin-linux-amd64.tar.gz` 及 `.sha256`。
  - `xmb-agent` 收到 `upgrade_agent` 时优先拉取轻量包，仅当返回 HTTP `404`（兼容旧版 Release）时自动回退至完整包；校验不匹配、HTTP 5xx 或二进制自检失败均直接报错中止，不静默回退。
- ✅ **轻量入站查询与分页瘦身**：
  - 扩展 `GET /panel/api/inbounds/options` 返回轻量展示与流量字段（`network`、`security`、`up`、`down`），并新增 `GET /panel/api/inbounds/node/:nodeId` 返回单节点轻量入站摘要；拓扑页与节点详情页轮询不再拉取含全量客户端凭证的 `/panel/api/inbounds/list`，编辑入站时按需请求 `GET /panel/api/inbounds/get/:id`。
  - `GET /panel/api/clients/paged` 支持 `omitSummary=true`（供全局命令面板跳过统计聚合），并在无自定义复杂排序时下推至 SQL 层过滤、排序与分页。

### 已确认（2026-12-16 v2.1.0 独立化与架构演进规划）
- ✅ **总体原则**：以 `v2.0.10`（`b15a675c`）为基线，分六个阶段推进 XMB 独立化与稳定性重构；严格保留原始来源说明与许可证、业务配置、当前版本号、既有环境变量与数据路径兼容、第三方依赖、数据库结构及 Agent 协议兼容，禁止无界限的泛化全局替换。
- ✅ **六个阶段划分**：
  1. **阶段 1 · 模块迁移（Go 模块独立化）**：将 `go.mod` 与全部内部 Go 导入（含测试）从 `github.com/mhsanaei/3x-ui/v3` 精确迁移至 `github.com/whjacksonli/xmb/v2`，同步 `.github/workflows/release.yml` 主控与 Agent 的四个 `-X` 链接参数、`.golangci.yml` 的 `goimports` `local-prefixes` 及 `AGENTS.md` 模块信息；不升级第三方依赖，不改业务配置、版本号、旧环境变量、DB 结构与 Agent 协议。
  2. **阶段 2 · 环境变量兼容**：补齐 `XMB_*` 环境变量体系，并对旧 `XUI_*` 环境变量保持读取兼容与明确优先级，确保既有部署无感升级：
     - **统一读取优先级与空值/无效值语义**：在 `internal/config` 新增统一环境变量辅助方法（`LookupEnvWithKey` / `LookupEnv` / `Getenv` / `GetenvDefault` / `GetenvTrimmed` / `GetenvTrimmedDefault` / `GetPositiveIntEnv`）及统一业务读取入口（`GetRepository`、`IsPprofEnabled`、`IsFail2banConfigured`、`IsFail2banEnabled` 等）；读取顺序严格为「优先 `XMB_*`（只要已设置即生效，含显式空值或无效值，按原字段语义处理而不静默回退到旧 `XUI_*`，避免错连旧数据库或绕过显式禁用）→ 未设置时回退对应 `XUI_*` → 均未设置时使用原默认值」。保留 Go 原生 `GOGC`/`GOMEMLIMIT` 最高优先级、CLI 参数与 Agent RPC `req.Repo` 显式覆盖语义及 Agent 原生 `XMB_*` 参数。
     - **统一仓库地址优先级与自定义仓库透传**：主控检查更新/自更新（`PanelService`）与生成 Agent 安装命令（`NodeService`）统一改用 `config.GetRepository()` / `config.GetCustomRepository()`，消除此前两处 `XUI_REPO`/`XMB_REPO` 优先级相反的不一致，统一按 `XMB_REPO` > `XUI_REPO` > `whjacksonli/xmb` 解析；当主控显式配置合法自定义仓库（非默认仓库）时，除脚本下载 URL 外，自动在 `sudo env XMB_REPO='<repo>' bash -s --` 中透传给安装脚本，并在 `upgrade_agent` RPC 既有 `Repo` 字段中下发，未指定自定义仓库时留空以保留 Agent 自身设置。
     - **脚本与升级过渡兼容**：`install.sh`、`update.sh`、`xmb.sh` 及 `frontend/vite.config.js` 均采用 `XMB_*` 优先、`XUI_*` 回退；新安装或显式写入 `/etc/default/xmb`（PostgreSQL 配置、新持久化的 Fail2ban 偏好）时保留既有用户配置项并同时写入 `XMB_*` 与 `XUI_*`（安装过程同时导出两者，且 `setup_fail2ban` 向旧版 `/usr/bin/xmb` 桥接 `XMB_ENABLE_FAIL2BAN`），确保 `main` 新脚本安装旧稳定包（如 `v2.0.10`）时旧版服务与 CLI 仍正确连接 PostgreSQL 而不误用 SQLite；升级过程不重写既有 `/etc/default/xmb` 中的旧 `XUI_*` 条目；主控启动 `update.sh` 与脚本跨脚本调用同时注入 `XMB_*` 与 `XUI_*`，保证新旧脚本过渡互操作。
     - **非公开变量保留边界**：`/etc/xmb/install-result.env` 的 `XUI_*` 字段属于安装结果文件输出契约（含 `XUI_ACCESS_URL`、`XUI_API_TOKEN` 等非环境变量字段），`window.X_UI_*` 属于前端注入协议字段，`XUI_IN_DOCKER`、`XUI_DB_JOURNAL_MODE` 为无生产读取的废弃项，`XUI_SMOKE_VERSION` 为冒烟脚本局部变量，均不作机械替换或公开 `XMB_*` 迁移。
  3. **阶段 3 · 历史命名清理与遗留死代码清理**：在兼容边界内系统清理代码内部、提示文案、工程配置及脚本中遗留的 `3x-ui` / `x-ui` 历史命名，并按独立提交清理经引用与测试证明的死代码：
     - **模板与前端全局变量统一（双写兼容）**：服务端 HTML 注入（`internal/web/controller/dist.go`）与 Vite 开发插件（`frontend/vite.config.js`）优先写入 `window.XMB_BASE_PATH`、`window.XMB_CUR_VER`、`window.XMB_DB_TYPE`，同时继续双写旧 `window.X_UI_BASE_PATH`、`window.X_UI_CUR_VER`、`window.X_UI_DB_TYPE` 供旧页面/外部脚本兼容；前端统一经 `frontend/src/lib/runtime-globals.ts` 读取（优先 `XMB_*`，回退 `X_UI_*` 及 `<meta name="base-path">`），Vite `renderBuiltUrl` 运行时同步改为 `window.XMB_BASE_PATH || window.X_UI_BASE_PATH || '/'`，并覆盖 HTTP、WebSocket、登录/登出、设置导出与非根路径回归测试。
     - **可见产品名、日志、内部符号与工程配置统一**：`internal/logger/logger.go` 日志文件名统一为 `xmb.log`；`internal/web/controller` 内部 `XUIController`/`NewXUIController` 统一为 `PanelController`/`NewPanelController`；清理 Go 生产代码与 `model.go` 中遗留的 `3x-ui` / `x-ui` 注释描述并通过 `openapigen` 重生成 `frontend/src/generated/`（不手改生成物）；`install.sh`、`update.sh`、`xmb.sh` 内部变量与函数名从 `xui_*` 统一为 `xmb_*`（同步更新脚本测试桩）；`deploy/test/smoke-noninteractive.sh` 更新至 `/usr/local/xmb/xmb` 与 `/etc/xmb/install-result.env`；统一 `.vscode/launch.json`、`.vscode/tasks.json`、`CONTRIBUTING.md` 与 `README.md` 中的过时命名与技术栈说明。
     - **经验证的死代码独立提交清理**：仅删除全仓引用与测试证明零调用的遗留死代码并独立提交，包括：前端已移除 `/panel/api/server/status` 的旧探针模块（`useStatusQuery.ts`、`models/status.ts`、`schemas/status.ts`）及 `queryKeys.ts` 中已移除接口键（`server.status`、`hosts`、`clients.groups`）；后端零引用的 `websocket.BroadcastStatus` 与 `internal/util/sys` 中的主机探针函数（`procmem.go`、`psutil.go` 及 `sys_*.go` 中 `GetTCPCount`/`GetUDPCount`/`GetConnectionCount`/`CPUPercentRaw`，保留 `SIGUSR1`）；`setting.go` 中 5 个零引用的旧多面板 `nodeMtls*` 默认键；`frontend/src/utils/index.ts` 中零引用的 `ArrayUtils`/`URLBuilder`/`FileManager` 及遗留多语言/波斯历逻辑（`LanguageManager`/`CookieManager`，`IntlUtil` 统一简体中文 `zh-CN` 且不再写 `lang` cookie 或触发刷新）；`internal/web/translation/zh-CN.json` 裁剪至仅保留 Go 后端 `I18nWeb` 实际引用的词条（移除死 LDAP/NordVPN/MTProto/WireGuard 入站/Telegram/旧前端词条）。
     - **保护与兼容保留边界（不改动）**：保留 GPL `LICENSE`、`.github/FUNDING.yml`、`design/`、`CLUSTER_DESIGN.md`、`NEXT_ITERATION.md` 及与 `gzjacktang/3x-ui` 的隔离边界声明；不改数据库表结构、保留停用列（含 `nodes.role`、`nodes.cpu_pct` 等、`clients.tg_id`/`wg_*`、`inbounds.origin_node_guid`）及历史 seeder 名称与旧 `panelProxy`/`tgBotProxy` 清理迁移；不改对外 API、Agent 协议、`panelGuid`/`OriginNodeGuid`（跨节点在线归属仍在使用）；保留旧目录/旧服务迁移（`/etc/x-ui`、`x-ui.service`、`x-ui.db`）、`XUI_*` 环境变量回退、`/etc/xmb/install-result.env` 的 `XUI_*` 契约、Fail2ban `3x-ipl` jail 与 `3xipl*.log`、PostgreSQL 默认库/用户 `xui`、浏览器 `xmb-theme` 持久化键、出站 WARP/WireGuard 与 UFW 接管导入；不升级或修改 `go.mod`/`go.sum` 及前端第三方依赖。
  4. **阶段 4 · 同步订阅稳定性**：在 `v2.0.10` 已有 `syncBatchRelayChanges`、批量续期、面板推送合并与订阅查错基础上查缺补漏，增强配置下发同步、状态收敛与订阅生成链路的并发及异常处理稳定性：
     - **转发批量操作按节点合并同步与版本确认**：`ForwardService.Bulk` 的 `enable`、`disable`、`resetTraffic`、`delete`、`renew`、`migrate` 与单条删除/启停/重置均在事务内复核最新记录并按乐观条件（`relay_node_id` 及迁移场景下端口）校验 `RowsAffected`，防止并发迁移导致清理错节点或残留旧监听，保持逐项校验、冲突跳过及原节点清理与下游依赖级联；`ForwardService.Create` 在保留 `enable` 列 `default:true` 定义的前提下，于创建事务内显式持久化 `enable = false` 并同步内存状态，杜绝禁用新建被 GORM 默认值回填为启用并误下发；批量变更按受影响非前置机中转节点合并调用 `syncBatchRelayChanges`（整批每节点仅下发一次同步与一次面板广播）；远端 `SyncAgentNode` 仅在回报 `AppliedRev == rev` 且满足 `(config_rev, config_dirty_at)` CAS 条件时清除 `config_dirty`，增量热更新发现节点存在未收敛积压版本时直接回退全量同步，断开、失败或并发新变更期间均保留待同步标记；本机热应用（`applyLocalMasterForwardBatchWithMeta` / `Upsert` / `Delete`）加锁串行执行，应用前按当前数据库与本机 `QuotaExceeded` 状态重算有效监听操作（绝不凭旧操作将已禁用/已删/超额监听重新加回），严格校验 `GetXrayConfig`、`ApplyRoutingConfig`、`DelInbound`、`AddInbound` 错误，仅在整批成功、未超额、期望版本与积压核对完全匹配且无待重启标记时才 CAS 确认版本，未知版本、版本错位、超额或并发新变更均保留待同步并调度 `XrayService.restartXray` 可靠收敛。
     - **入站、节点与下游转发级联同事务一致**：将入站端口与分享地址变化（`InboundService.UpdateInbound`）、节点对外地址变化与 Agent 首次握手回填（`NodeService.UpdateAgentNode` / `HandleAgentHello`）、下游转发节点或监听端口变化（`ForwardService.Update` / `Bulk(migrate)`）对上游关联转发的 `target_host` / `target_port` 与脏节点标记更新统一纳入同一数据库事务；任一关联更新失败则整笔回滚并直接返回错误，禁止继续按成功下发或静默吞错；握手回填失败时保持未回填状态以便下次握手可靠重试。
     - **无效变更零重建与恢复生效**：完善 `forwardRuntimeChanged` 及 `ForwardService.Create` / `Update` / `SetEnable` / `Delete` 与 `InboundService.UpdateInbound` 判定，仅修改备注、自定义订阅名、排序、未改变实际激活状态的有效期/流量额度或处于非激活态的变更（含非激活态迁移、自定义前置机）不递增 `config_rev`、不标脏、不下发 Agent 或触发本机 Xray 重建；当因延长有效期、增额、重置流量或重新启用导致实际运行或探测状态恢复可用时仍立即标脏并下发同步。
     - **订阅与分享错误处理、策略统一及转发排序语义修正**：新增错误透传版全局流量叠加 `overlayGlobalTrafficStrict` 与统一用户订阅状态判定 `evaluateClientSubState`，在订阅拉取（`SubService.Resolve`）、订阅预览（`SubService.PreviewByEmail`）、单转发分享（`ForwardService.GetShareLinks`）、顺序保存（`SaveOrderByEmail`）及转发信息补齐中严格区分记录不存在与数据库错误，任意 `forwards` / `nodes` / `inbounds` / `client_inbounds` / `clients` / `client_traffics` / `client_global_traffics` / `client_external_links` / `settings` 查询失败均 fail-closed 返回非 404 错误，杜绝不完整订阅或意外泄露直连落地；`GetShareLinks` 同步对齐多跳链节点/规则启停、配额与仅本机回退 `fallbackHost` 策略；前端 `loadClientShareLinks` 与 `UserShareModal` 在转发列表或预览接口失败时 fail-closed 不降级泄露直连；保持 `forwards.sub_sort_index` 表结构与列默认值 `default:1` 不变，保留旧版默认存储值 `1` 作为“未显式排序、继承末端入站顺位”及 `>= 2` 既有显式顺位语义，使用现有整型列内的哨兵值 `-1`（`ForwardExplicitFirstSortIndex`）持久区分新保存的“显式全局第一名”与旧版默认继承，重复启动迁移保留 `-1` 仅修复 `NULL/0/<-1` 为 `1`，转发更新与批量迁移保持原存储语义，对外 API 输出归一化为 `>= 1` 的 1-based 顺位，且显式全局第一名以 `subRank = -1` 排在默认 `sub_sort_index = 1` 的未排序直连入站之前（同时保持用户个人 `sub_item_order` 最高优先），使无个人排序的其他用户即使额外绑定默认直连入站也能看到正确全局第一名且不破坏旧数据顺序。
  5. **阶段 5 · 升级恢复及分批升级**：强化主控升级前预检、停服一致备份、有界健康检查与安全回滚闭环，并引入 Agent 共享并发控制与分批升级能力，降低主控与集群升级风险：
     - **主控升级加固与安全回滚（沿用 `update.sh`）**：`install.sh` 对已有安装继续委托给 `update.sh`；`update.sh` 增加互斥锁（优先 `flock`，无 `flock` 时退回原子目录锁 + 进程存活检测）防并发冲突、分区可用空间预检（暂存、安装与备份目录各自校验）与前置依赖/数据库备份条件校验；停服后在清理目录之外（默认 `/var/backups/xmb/upgrade-...`，权限 `0700`，敏感文件 `0600`，严禁向日志/状态暴露凭据）一致备份旧程序目录、CLI（`/usr/bin/xmb`）、systemd unit、环境与配置文件及数据库（SQLite 停服后优先 `sqlite3 .backup` 合并 WAL，无 `sqlite3` 时连同 `-wal`/`-shm` 一致拷贝；PostgreSQL 校验 DSN 与 `pg_dump` 后通过环境变量凭据而非命令行明文执行原生 `pg_dump --format=custom` 并校验产物，无法安全备份时直接中止升级并恢复原服务运行）。升级启动后执行有界健康检查：必须同时满足 `systemctl is-active --quiet xmb` 与 `systemctl show -p ActiveState -p SubState -p MainPID xmb` 命令成功返回、状态为 `ActiveState=active`（且 `SubState` 为空或 `running`）、有效正整数 `MainPID` 连续稳定及本机端口探测通过；严禁在 `systemctl show` 失败或返回空输出时直接放行，任一环节异常均重置连续计数并按有界超时重试，到期判定失败；安装阶段或确认数据库结构未发生变更时的启动/健康检查失败可安全恢复旧程序、CLI 与 unit 并重启验证；数据库迁移（`xmb migrate`）失败或无法确认旧版数据库兼容时，严格遵循既有约定不直接重启旧程序、不自动覆盖数据库，保持停服并在状态与输出中给出备份路径及 `RESTORE.txt` 恢复步骤。
     - **主控升级状态协议向后兼容与前端展示**：保持 `GET /panel/api/server/getUpdateStatus` 既有 `runId` 字符串、`state`（`pending`/`success`/`failed`）、`exitCode`、`finishedAt` 契约不变，向下兼容旧主控调用新 `update.sh`；在已有 `PanelUpdateStatus` 上按需扩展 `phase`、`reason`、`rollbackState`、`backupPath`、`recoveryHint`、`targetVersion`、`updatedAt` 并纳入 `openapigen` 生成；前端在系统设置「备份与维护」页接入主控版本检查、触发升级与状态轮询展示，呈现当前/失败阶段、原因、回滚状态、备份路径与恢复提示。
     - **Agent 共享并发控制与分批升级**：自动升级、单台手动升级与批量升级统一经过共享协调器（`agentUpgradeCoordinator`），默认全局并发上限 3 台并按 `nodeId` 严格防重复；并发名额不以 `upgrade_agent` RPC 返回 `restarting` 结束，而是持续持有至目标版本 Agent 重新上线并完成既有 20 秒稳定会话确认，或明确回报回滚/版本未变/RPC 失败/有界超时后才释放名额并派发下一节点（稳定期内断连自动取消确认并继续在总超时内等待）；协调器保留有界批量任务历史并在主控启动与定时任务中清理主控重启遗留的过期升级状态；新增 `/panel/api/nodes/upgradeAgentsBatch`、`/panel/api/nodes/upgradeAgentsStatus`、`/panel/api/nodes/upgradeAgentsBatch/retry` 供前端节点页多选节点分批升级、实时查看排队/升级/重启/20 秒稳定确认/跳过/失败/自动回滚原因，并支持一键重试失败项；自动跳过离线、禁用、本地、前置机、不支持或已最新节点，自动升级尊重 `agentAutoUpgrade` 开关且手动单台与批量升级始终可用；不改变 DB 结构与 Agent 协议，完整保留被控端轻量包优先、404 回退完整包、`-version` 自检与 3 分钟/3 次失败自动回滚逻辑。
  6. **阶段 6 · 按职责拆分与整体验收**：仅做行为不变的结构重构，对仍明显超载的六个核心文件按领域边界拆分至同包专用文件或相邻组件，严格保留所有导出/内部接口、初始化与迁移顺序、锁语义、数据库事务、JSON/OpenAPI 契约、HTTP 路由与既有运行行为（避免为了行数拆出薄层）：
     - `internal/web/service/forward.go`：拆出 `forward_bulk.go`（批量启停/清零/删除/续期/迁移与配额对账 `Bulk`/`ReconcileQuotas`）与 `forward_sync.go`（单节点热更新、本机主控批处理串行同步、`localForwardApplyMu` 与上下游转发端点事务级联计划），原文件保留表单校验、CRUD、链路富化与分享链接。
     - `internal/web/service/sub_service.go`：拆出 `sub_order.go`（订阅项键生成、个人排序解析/保存、转发全局排序哨兵编码与候选稳定排序）与 `sub_links.go`（各协议 URI 构建、传输/TLS/REALITY/XHTTP/FinalMask 参数序列化与分享地址解析），原文件保留订阅状态判定、解析入口与预览编排。
     - `internal/web/service/node_agent.go`：拆出 `node_agent_endpoints.go`（主控接入地址解析、安装命令构建、证书校验/指纹读取与在线节点批量切换接入地址）与 `node_agent_config.go`（节点收敛触发、配置全量下发 `SyncAgentNode` 与节点 Xray 配置构建 `BuildNodeXrayConfig`），原文件保留实时流量缓存、节点增删改令牌管理与 Agent 会话回调。
     - `cmd/xmb-agent/supervisor.go`：拆出 `supervisor_apply.go`（配置全量同步、入站/用户热变更、断连驱逐与本地存储变更应用）与 `supervisor_process.go`（Xray 子进程启停重启、端口预检与配置校验、日志环形缓冲、配置文件原子落盘与路由规则规范化），原文件保留监督器状态、启动初始化、探针/防火墙委托、诊断 RPC、流量采集与 Xray 升级。
     - `internal/database/db.go`：拆出 `migrations.go`（`initModels` 与各类表结构、索引、外键、历史协议/流量兼容迁移）与 `seeders.go`（`runSeeders` 与全部历史记录驱动的一次性初始化/数据修复任务），原文件保留连接与 SQLite/PostgreSQL 初始化、连接池、本机节点引导及数据库工具函数，严格保持 `InitDB → initModels → runSeeders → ensureLocalMasterNode` 执行顺序不变。
     - `frontend/src/features/nodes/NodeInboundDrawer.tsx`：拆出 `inboundDrawerForm.ts`（常量、表单草稿初始化、纯数据校验与线协议载荷构建、Fallback 子入站默认推导）、`InboundSecurityStep.tsx`（第 3 步安全模式、REALITY 就近探测/密钥/限速与 TLS/Hysteria2 证书表单）及 `InboundFallbacksSection.tsx`（VLESS/Trojan 回落规则编辑区块），保持全部交互、文案、`aria-label` 与回归测试断言不变。

### 待确认
- 暂无，可以按 P0 第 8 节开工。

### 已确认（2026-12-18 v2.1.1 升级改进补充）
- ✅ **安装结果文件双写兼容（修订阶段 2/3 中 `install-result.env` 仅写 `XUI_*` 的边界）**：`install.sh` 的 `write_install_result` 在保持 `/etc/xmb/install-result.env` 路径、`0600` 权限、`printf '%q'` 转义、`SERVER_IP_UNKNOWN` 回退及成功/失败均恢复调用方 `umask` 的前提下，同时双写等值的 `XMB_*`（`XMB_USERNAME`、`XMB_PASSWORD`、`XMB_PANEL_PORT`、`XMB_WEB_BASE_PATH`、`XMB_ACCESS_URL`、`XMB_API_TOKEN`、`XMB_DB_TYPE`）与原有 7 个 `XUI_*` 字段，兼顾新脚本 `XMB_*` 消费与外部存量 `XUI_*` 消费兼容。
- ✅ **前端开发代理后端地址可配置**：`frontend/vite.config.js` 支持通过进程环境变量或 `frontend/.env.local` 配置 `VITE_BACKEND_URL`（默认 `http://localhost:2053`），自动同步作用于 HTTP 与 WebSocket（`http→ws`、`https→wss`）开发代理，保留既有 `webBasePath` 改写、SPA 路由绕过与构建行为。
- ✅ **统一对外错误脱敏与本地门禁脚本**：扩展 `internal/util/common` 错误链包装与对外消息提取（保留 `Unwrap` 错误链，面板日志记录脱敏摘要，拦截内部 SQL/DSN/堆栈细节外泄至 API 响应，并在 HTTP 恢复中间件统一返回安全响应）；新增 `scripts/check-no-line-comments.sh` 与 `scripts/test-local.sh` 执行本地静态检查与编译验证（本机仅 `go test -c` 编译不运行测试，完整测试交由 CI）。

### 已确认（2026-12-23 v2.1.1 测试补充）
- **REALITY 默认推荐域名（2.1.1-2）**：从面板预设和主控、Agent 共用的默认探测列表移除 `www.microsoft.com`。新建入站及空值回退沿用现有首个候选 `www.cloudflare.com:443` 和对应的 SNI，保留手动输入及已配置的目标。
- **Xray 版本切换（2.1.1-1）**：忽略版本号开头的 `v`，当前与目标版本相同时禁用升级并阻止重复请求。仅在当前版本为最新时提示「已是最新版本」，保留切换其他版本的能力。
- **TLS 证书（2.1.1-3）**：入站表单使用文件证书时，OCSP Stapling 默认关闭，保留证书热重载。编辑时处理旧表单自动写入的 3600 秒默认值，保留其他显式设置。
- **SOCKS5 出站（2.1.1-4）**：兼容旧版单服务器、单账号配置，按扁平格式读写、预检和下发，升级前保证节点使用兼容配置。保留出站标签、分流规则和认证信息，无法无损转换时明确提示。升级预检失败时显示出站标签及原因，隐藏凭据。

### 已确认（2026-12-30 v2.1.2 测试补充：多传输共存下的按入站 VLESS Flow 流控适配与覆盖）
- ✅ **用户表单流控策略升级为按入站自动适配 + 按挂载入站独立切换（2.1.2-1）**：
  - 去除原「`xtls-rprx-vision（TCP+REALITY/TLS 推荐）` / `无流控（XHTTP / WS / gRPC）`」二选一互斥误导，提供三档流控预设：
    1. `自动适配（推荐：TCP 启用 Vision，XHTTP / WS / gRPC 无流控）`（新建用户默认）：对支持流控的 `TCP` 入站（`TCP + REALITY/TLS` 或 `TCP + vlessenc`）自动启用 `xtls-rprx-vision`，对 `XHTTP`（含 `XHTTP + vlessenc`）、`WS`、`gRPC`、`HTTPUpgrade` 等非 TCP 入站默认不启用流控。
    2. `全部支持流控入站启用 Vision（含 VLESS 加密 XHTTP）`：对所有 `tlsFlowCapable` 入站（含开启 `vlessenc` 的 `XHTTP`）启用 `xtls-rprx-vision`，普通无加密 `XHTTP / WS / gRPC` 仍自动无流控。
    3. `全部无流控（所有入站关闭 Vision）`：所有入站均不启用流控。
    - 当各入站通过独立切换形成混合组合时显示 `按入站独立设置（自定义）`。
  - 在「挂载节点入站」卡片展示传输协议标签（如 `VLESS·TCP :443`、`VLESS·XHTTP :14444`），已勾选的支持流控入站（`tlsFlowCapable`）可直接点击卡片上的 `Vision / 无流控` 胶囊按入站独立开关；不支持流控的 VLESS 入站显示静态 `无流控` 标识。
- ✅ **后端按入站 `inboundFlows` 精确读写与默认流控意图保留**：
  - `GET /panel/api/clients/get` 同步返回 `inboundFlows`（`map[int]string`，对应 `client_inbounds.flow_override`）；当用户尚未挂载任何支持流控的入站（空挂载或仅挂载普通 XHTTP / SS / Hy2 等无流控入站）时回退读取持久化的 `clients.flow` 默认流控意图，避免回显掉回「无流控」。
  - `ClientCreatePayload`（`POST /panel/api/clients/add`、`bulkCreate`）、`POST /panel/api/clients/update`（`UpdateByEmailJSON`）与 `POST /panel/api/clients/:email/attach` 均支持可选 `inboundFlows`（`map[int]string`），每个入站写入前统一经 `clientWithInboundFlow` 按入站能力门控；未传 `inboundFlows` 的调用保持原行为完全向后兼容。
  - `SyncInbound` 在无流控入站同步或兄弟入站仍持有非空流控时不覆盖 `clients.flow` 的默认流控意图；`ClientService.Create` 在仅挂载无流控入站或按入站覆盖时保留用户默认 `clients.flow`；`Attach` 与 `BulkAttach` 在无显式 `inboundFlows` 时优先读取现有支持流控入站的有效流控决策，若尚未挂载支持流控的入站则回退使用 `clients.flow`。
  - `InboundService.UpdateInbound` 仅在入站由「不支持流控」切换为「支持流控」时自动恢复兄弟入站的 Vision 流控，不覆盖原本已支持流控入站上的显式空流控。

### 已确认（2026-12-31 v2.1.2 测试补充：XHTTP 转发与入站上下行分离订阅、流控清理与 REALITY SNI 一致性）
- ✅ **转发规则支持 XHTTP 上下行分离（前后端 XHTTP 与 REALITY/TLS 参数自定义）并标准化 `extra.downloadSettings` 导出（2.1.2-2）**：
  - `forwards` 表新增文本列 `xhttp_sub_config`（JSON 序列化 `ForwardXhttpSubConfig`，仅作用于订阅与分享链接导出，不改变中转节点 `tunnel` Xray 运行时配置，修改时零节点重启）；支持单跳入站转发、多跳链路（优先链首配置，未配时沿链路继承下游配置）及外部 `vless://` XHTTP 转发。
  - 转发表单新增「XHTTP 上下行分离（自定义前后端订阅参数）」开关与「从目标入站一键带入直连下行参数」快捷填充，同时允许管理员自由填写/覆盖：
    - **前端（上行链路）**：上行连接地址与端口（留空用本中转入口）、XHTTP 参数（`mode`、`path`、`host`、`xPaddingBytes`）及外层安全参数（继承目标入站 / `reality` / `tls` / `none` 及对应 `sni`、`publicKey`、`shortId`、`fingerprint`、`alpn`、`spiderX`）。
    - **后端（下行链路 `downloadSettings`）**：下行直连地址与端口、XHTTP 参数（`path`、`host`、`xPaddingBytes`）及安全参数（`reality` / `tls` / `none` 及对应 `serverName`、`publicKey`、`shortId`、`fingerprint`、`alpn`、`spiderX`）。
  - 同时增强 XHTTP 入站自身的独立下载通道表单与订阅序列化：新增「一键带入当前入站直连参数」按钮与下行 `xPaddingBytes` 输入；前后端导出 `extra.downloadSettings` 时统一确保 `realitySettings` 输出标准 `"publicKey"` 字段（兼容 Shadowrocket、v2rayN 与 Xray-core 26.x），并在下行 `xhttpSettings` 中同步输出 `xPaddingBytes`。
- ✅ **入站切换为 XHTTP 等无流控传输时彻底清空残留 `clients[].flow`（2.1.2-3）**：
  - 前端入站抽屉构建载荷、后端入站新增/更新及数据库启动迁移均对不支持 TLS Flow 的 VLESS 入站（如未启用 `vlessenc` 的 `XHTTP / WS / gRPC / HTTPUpgrade`）自动清空 `settings.clients[].flow` 与对应 `client_inbounds.flow_override`（同时保留 `clients.flow` 全局默认流控偏好不被清空），消除 Xray 26.x 因残留 `xtls-rprx-vision` 产生的客户端/服务端双向拒绝死锁。
- ✅ **REALITY 探测与入站保存确保 `target` 主机名包含于 `serverNames`（2.1.2-4）**：
  - `realityscan` 在目标域名通过证书校验（如 `www.amazon.com` 命中通配符 SAN `*.amazon.com`）时，自动将该域名置于返回 `serverNames` 首项；前端入站表单在选用探测结果与保存 REALITY 配置时同样保证 `target` 域名自动并入 `serverNames`，避免客户端填写 `target` 同名 SNI 时不命中 `serverNames` 触发静默回落。
