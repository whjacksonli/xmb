import { useState } from 'react';
import { useInRouterContext, useNavigate } from 'react-router-dom';
import { Cloud, Copy, KeyRound, Settings, ShieldAlert } from 'lucide-react';
import { Modal } from '@/components/ui/dialog';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import {
  AgentNodeProvisionResultSchema,
  type AgentNodeProvisionResult,
} from '@/generated/zod';
import { ClipboardManager, HttpUtil } from '@/utils';
import { getPanelBasePathPrefix } from '@/lib/runtime-globals';
import { getMessage } from '@/utils/messageBus';
import { parseMsg } from '@/utils/zodValidate';

export interface NodeInstallModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  nodeId: number | null;
  info: AgentNodeProvisionResult | null;
  onUpdatedInfo: (next: AgentNodeProvisionResult) => void;
}

function RouterSettingsNavButton({ onNavigate }: { onNavigate: () => void }) {
  const navigate = useNavigate();
  return (
    <Button
      variant="secondary"
      size="sm"
      onClick={() => {
        onNavigate();
        navigate('/settings');
      }}
    >
      <Settings className="h-3.5 w-3.5" />
      前往系统设置
    </Button>
  );
}

function SettingsNavButton({ onNavigate }: { onNavigate: () => void }) {
  const inRouter = useInRouterContext();
  if (!inRouter) {
    return (
      <Button
        variant="secondary"
        size="sm"
        onClick={() => {
          onNavigate();
          window.location.assign(`${getPanelBasePathPrefix()}/panel/settings`);
        }}
      >
        <Settings className="h-3.5 w-3.5" />
        前往系统设置
      </Button>
    );
  }
  return <RouterSettingsNavButton onNavigate={onNavigate} />;
}

export function NodeInstallModal({
  open,
  onOpenChange,
  nodeId,
  info,
  onUpdatedInfo,
}: NodeInstallModalProps) {
  const [rotating, setRotating] = useState(false);

  const hasPlainToken = Boolean(info?.nodeToken);
  const isCdnMode = info?.connectMode === 'cdn';
  const masterPublicKey = info?.masterPublicKey ?? '';
  const hasMasterKey = Boolean(masterPublicKey);
  const usePin = Boolean(info?.usePin ?? info?.certSha256);
  const insecureTls = Boolean(info?.insecureSkipTlsVerify);
  const fallbacks = info?.fallbacks ?? [];

  const copyCommand = async () => {
    if (!info?.installCommand) return;
    const ok = await ClipboardManager.copyText(info.installCommand);
    if (ok) getMessage().success('已复制一键安装命令');
  };

  const rotateToken = async () => {
    if (!nodeId) return;
    setRotating(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/rotateToken/${nodeId}`);
      if (msg?.success) {
        const parsed = parseMsg(msg, AgentNodeProvisionResultSchema, 'nodes/rotateToken');
        if (parsed.obj) onUpdatedInfo(parsed.obj);
      }
    } finally {
      setRotating(false);
    }
  };

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title={`Agent 部署命令${info?.node?.name ? ` · ${info.node.name}` : ''}`}
      description="仅支持 Debian / Ubuntu (Linux amd64)。在目标服务器上以 root 执行以下命令即可自动注册并连回主控。"
      className="max-w-2xl"
      footer={
        <>
          <Button variant="outline" disabled={rotating || !nodeId} onClick={rotateToken}>
            <KeyRound className="h-3.5 w-3.5" />
            {rotating ? '正在轮换…' : '重新生成令牌'}
          </Button>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
          <Button disabled={!hasPlainToken} onClick={copyCommand}>
            <Copy className="h-3.5 w-3.5" />
            复制安装命令
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {info?.cloudflareDetected ? (
          <div className="flex flex-wrap items-start justify-between gap-2.5 rounded-xl border border-[color:var(--xmb-inbound)]/35 bg-[color:var(--xmb-inbound)]/10 p-3 text-xs">
            <div className="flex min-w-0 flex-1 items-start gap-2">
              <Cloud className="mt-0.5 h-4 w-4 shrink-0 text-[color:var(--xmb-inbound)]" />
              <div className="space-y-1">
                <div className="font-semibold text-[color:var(--xmb-text)]">
                  检测到面板在 Cloudflare 后面
                </div>
                <div className="text-[color:var(--xmb-text-muted)]">
                  两种接入模式均默认启用 Ed25519 + X25519 端到端加密握手（与证书续期解耦）。直连源站可配置灰云域名或主控 IP 绕过 CDN；经 CDN / 反代可隐藏主控 IP，建议同时开启「信任 Cloudflare 真实来源 IP」。
                </div>
              </div>
            </div>
            <SettingsNavButton onNavigate={() => onOpenChange(false)} />
          </div>
        ) : null}

        {!hasPlainToken ? (
          <div className="flex items-start gap-2 rounded-xl bg-[color:var(--xmb-warn)]/12 p-3 text-xs text-[color:var(--xmb-warn)]">
            <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" />
            <span>
              出于安全设计，主控数据库只保存令牌哈希。如需获取完整可执行安装命令，请点击下方「重新生成令牌」（旧连接将立即失效）。
            </span>
          </div>
        ) : null}

        <div className="space-y-1">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">一键安装命令</span>
            <div className="flex flex-wrap items-center gap-1.5">
              <Badge tone={isCdnMode ? 'purple' : 'primary'}>
                {isCdnMode ? '经 CDN / 反代' : '直连源站'}
              </Badge>
              {hasMasterKey ? (
                <Badge tone="green">Ed25519 + X25519 端到端加密</Badge>
              ) : (
                <Badge tone={usePin ? 'green' : 'amber'}>
                  {usePin ? '启用证书指纹 --pin' : '系统 CA 校验（无 pin）'}
                </Badge>
              )}
              {insecureTls ? <Badge tone="neutral">--insecure-tls</Badge> : null}
            </div>
          </div>
          <pre className="xmb-inner overflow-x-auto whitespace-pre-wrap break-all p-3 font-mono text-xs text-[color:var(--xmb-text)]">
            {info?.installCommand || '—'}
          </pre>
        </div>

        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 text-xs">
          <div className="xmb-inner p-2.5">
            <div className="text-[color:var(--xmb-text-muted)]">主控 WSS 地址</div>
            <div className="mt-0.5 break-all font-mono text-[color:var(--xmb-text)]">
              {info?.masterWsUrl || '—'}
            </div>
          </div>
          <div className="xmb-inner p-2.5">
            <div className="text-[color:var(--xmb-text-muted)]">
              {hasMasterKey ? '主控 Ed25519 主机公钥（--master-key）' : 'TLS 证书 SHA-256 指纹'}
            </div>
            <div className="mt-0.5 break-all font-mono text-[color:var(--xmb-text)]">
              {hasMasterKey
                ? masterPublicKey
                : usePin
                  ? info?.certSha256
                  : isCdnMode
                    ? '已禁用（CDN 模式自动传递 --no-pin，走系统 CA）'
                    : '未配置证书（使用 WS 或系统 CA）'}
            </div>
          </div>
        </div>

        {fallbacks.length > 0 ? (
          <div className="xmb-inner space-y-1.5 p-2.5 text-xs">
            <div className="text-[color:var(--xmb-text-muted)]">
              备用接入地址（主地址连续失败 3 次后自动切换，每 10 分钟尝试回切）
            </div>
            {fallbacks.map((fb, idx) => (
              <div
                key={`${fb.masterUrl}-${idx}`}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-[color:var(--xmb-card-solid)]/60 px-2.5 py-1.5"
              >
                <span className="break-all font-mono text-[color:var(--xmb-text)]">
                  {fb.masterUrl}
                </span>
                <Badge tone={fb.certSha256 ? 'green' : fb.insecureSkipTlsVerify ? 'primary' : 'neutral'}>
                  {fb.certSha256
                    ? '带 --fallback-pin'
                    : fb.insecureSkipTlsVerify
                      ? '端到端加密（--fallback-insecure-tls）'
                      : hasMasterKey
                        ? '系统 CA + 端到端加密'
                        : '系统 CA（--fallback-no-pin）'}
                </Badge>
              </div>
            ))}
          </div>
        ) : null}
      </div>
    </Modal>
  );
}
