# frontend/AGENTS.md

前端约定（v2）。总规则见根目录 [AGENTS.md](../AGENTS.md)，设计见 [design/v2/UI.md](../design/v2/UI.md)，目录骨架见 [design/v2/P0.md](../design/v2/P0.md) 第 7 节。

## 现状说明
- `src/` 已完成 v2 整体重写（Tailwind CSS v4 + Radix UI 玻璃态风格），旧版 Ant Design、`i18next`、`persian-calendar-suite`、`uplot` 与 Storybook 已全部移除。
- 纯协议与链接工具位于 `src/lib/xray/`（附带 golden 与单元测试），Zod 校验位于 `src/schemas/`，后端结构生成物位于 `src/generated/`。

## 技术栈
React 19、Vite（版本固定，不用 `^`；升级后要验证 `npm run dev` 和 `npm run build`）、TypeScript strict、Tailwind CSS v4、shadcn/ui（组件代码放在 `src/components/ui/`，可以修改）、`@xyflow/react`、Recharts、lucide-react、flag-icons、TanStack Query、react-hook-form、Zod、CodeMirror 6。

## 规则
- 禁止 `//` 行注释；`no-explicit-any` 是错误级别。
- 只用函数组件和 hooks。
- 类型从 Zod 推导（`z.infer`），不要手写重复的类型；不要手改 `src/generated/`。
- 文案直接写中文，不用 i18n。
- 主题：默认浅色，可以切换深色（`<html class="dark">`，选择保存在 localStorage）。颜色只用 UI.md 第二节的设计 token（写成 Tailwind 主题变量），不要在组件里硬编码颜色。
- 服务端状态用 TanStack Query，mutation 后让相关查询失效；WebSocket 推送通过 bridge 写入查询缓存。
- 分享链接逻辑（`src/lib/xray/`）改完要运行 `npm run test`；只有确实需要改变输出时才更新快照（`npx vitest run -u`），不能为了让测试通过而更新快照。

## 入口和构建
- 两个入口：`index.html`（面板 SPA，路由挂在 `/panel` 下）和 `login.html`（登录和 2FA）。产物输出到 `internal/web/dist/`。
- 命令：`npm run dev`（:5173，默认代理到 Go 面板 `http://localhost:2053`，可通过进程环境变量或 `frontend/.env.local` 设置 `VITE_BACKEND_URL` 同步覆盖 HTTP 与 WebSocket 代理目标，需要先启动 Go）、`npm run lint`、`npm run typecheck`、`npm run test`、`npm run build`、`npm run gen`（构建前请按根目录 `.nvmrc` 切换到 Node 24，例如 `nvm use`）。
- `npm run build` 之后要重启 `go run .` 再看效果。
