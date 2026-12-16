# 非交互安装验证

`install.sh` 支持在 Debian / Ubuntu（Linux amd64）上通过环境变量执行无人值守安装（首选 `XMB_NONINTERACTIVE=1`，兼容旧 `XUI_NONINTERACTIVE=1`，或非 TTY 标准输入），自动生成随机凭据并写入 `/etc/xmb/install-result.env`（权限 `0600`；结果文件输出字段保留现有 `XUI_*` 契约以兼容外部消费脚本）。

- 容器冒烟脚本：[`test/smoke-noninteractive.sh`](test/smoke-noninteractive.sh)

常用环境变量（均可选，优先读取 `XMB_*`，未设置时自动回退对应 `XUI_*`）：
`XMB_USERNAME`、`XMB_PASSWORD`、`XMB_PANEL_PORT`、`XMB_WEB_BASE_PATH`、`XMB_SSL_MODE`（`none`|`ip`|`domain`）、`XMB_DOMAIN`、`XMB_ACME_EMAIL`、`XMB_ACME_HTTP_PORT`、`XMB_SSL_IPV6`、`XMB_SERVER_IP`、`XMB_DB_TYPE`（`sqlite`|`postgres`）、`XMB_DB_DSN`。
