import { ChevronDown, Sparkles } from 'lucide-react';
import type { ForwardXhttpSubConfig } from '@/generated/zod';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { InnerTile } from '@/components/xmb/GlassCard';
import {
  REALITY_FINGERPRINT_OPTIONS,
  TLS_FINGERPRINT_OPTIONS,
} from '@/features/nodes/inboundTransportDraft';

export type ForwardXhttpDownSecurity = 'reality' | 'tls' | 'none';
export type ForwardXhttpUpSecurity = '' | 'reality' | 'tls' | 'none';
export type ForwardXhttpUpMode = '' | 'stream-up' | 'packet-up' | 'auto';

export interface ForwardXhttpSubDraft {
  enabled: boolean;
  uplinkOpen: boolean;
  uplinkAddress: string;
  uplinkPort: string;
  uplinkMode: ForwardXhttpUpMode;
  uplinkPath: string;
  uplinkHost: string;
  uplinkXPaddingBytes: string;
  uplinkSecurity: ForwardXhttpUpSecurity;
  uplinkSni: string;
  uplinkFingerprint: string;
  uplinkAlpn: string;
  uplinkPublicKey: string;
  uplinkShortId: string;
  uplinkSpiderX: string;
  downlinkAddress: string;
  downlinkPort: string;
  downlinkPath: string;
  downlinkHost: string;
  downlinkXPaddingBytes: string;
  downlinkSecurity: ForwardXhttpDownSecurity;
  downlinkSni: string;
  downlinkFingerprint: string;
  downlinkAlpn: string;
  downlinkPublicKey: string;
  downlinkShortId: string;
  downlinkSpiderX: string;
}

export function createDefaultForwardXhttpSubDraft(): ForwardXhttpSubDraft {
  return {
    enabled: false,
    uplinkOpen: false,
    uplinkAddress: '',
    uplinkPort: '',
    uplinkMode: 'stream-up',
    uplinkPath: '',
    uplinkHost: '',
    uplinkXPaddingBytes: '',
    uplinkSecurity: '',
    uplinkSni: '',
    uplinkFingerprint: '',
    uplinkAlpn: '',
    uplinkPublicKey: '',
    uplinkShortId: '',
    uplinkSpiderX: '',
    downlinkAddress: '',
    downlinkPort: '443',
    downlinkPath: '',
    downlinkHost: '',
    downlinkXPaddingBytes: '100-1000',
    downlinkSecurity: 'reality',
    downlinkSni: '',
    downlinkFingerprint: 'chrome',
    downlinkAlpn: 'h2,http/1.1',
    downlinkPublicKey: '',
    downlinkShortId: '',
    downlinkSpiderX: '/',
  };
}

export function parseForwardXhttpSubDraft(
  cfg: ForwardXhttpSubConfig | null | undefined,
): ForwardXhttpSubDraft {
  const base = createDefaultForwardXhttpSubDraft();
  if (!cfg || !cfg.enabled) {
    return base;
  }
  const upMode: ForwardXhttpUpMode =
    cfg.uplinkMode === 'stream-up' ||
    cfg.uplinkMode === 'packet-up' ||
    cfg.uplinkMode === 'auto'
      ? cfg.uplinkMode
      : '';
  const upSec: ForwardXhttpUpSecurity =
    cfg.uplinkSecurity === 'reality' ||
    cfg.uplinkSecurity === 'tls' ||
    cfg.uplinkSecurity === 'none'
      ? cfg.uplinkSecurity
      : '';
  const dlSec: ForwardXhttpDownSecurity =
    cfg.downlinkSecurity === 'tls' || cfg.downlinkSecurity === 'none'
      ? cfg.downlinkSecurity
      : 'reality';

  const hasUplinkCustom = Boolean(
    cfg.uplinkAddress ||
      (cfg.uplinkPort && cfg.uplinkPort > 0) ||
      cfg.uplinkPath ||
      cfg.uplinkHost ||
      cfg.uplinkXPaddingBytes ||
      upSec ||
      cfg.uplinkSni ||
      cfg.uplinkPublicKey ||
      cfg.uplinkShortId ||
      cfg.uplinkFingerprint ||
      cfg.uplinkAlpn ||
      cfg.uplinkSpiderX,
  );

  return {
    enabled: true,
    uplinkOpen: hasUplinkCustom,
    uplinkAddress: cfg.uplinkAddress ?? '',
    uplinkPort: cfg.uplinkPort && cfg.uplinkPort > 0 ? String(cfg.uplinkPort) : '',
    uplinkMode: upMode || 'stream-up',
    uplinkPath: cfg.uplinkPath ?? '',
    uplinkHost: cfg.uplinkHost ?? '',
    uplinkXPaddingBytes: cfg.uplinkXPaddingBytes ?? '',
    uplinkSecurity: upSec,
    uplinkSni: cfg.uplinkSni ?? '',
    uplinkFingerprint: cfg.uplinkFingerprint ?? '',
    uplinkAlpn: cfg.uplinkAlpn ?? '',
    uplinkPublicKey: cfg.uplinkPublicKey ?? '',
    uplinkShortId: cfg.uplinkShortId ?? '',
    uplinkSpiderX: cfg.uplinkSpiderX ?? '',
    downlinkAddress: cfg.downlinkAddress ?? '',
    downlinkPort: cfg.downlinkPort && cfg.downlinkPort > 0 ? String(cfg.downlinkPort) : '443',
    downlinkPath: cfg.downlinkPath ?? '',
    downlinkHost: cfg.downlinkHost ?? '',
    downlinkXPaddingBytes: cfg.downlinkXPaddingBytes ?? '',
    downlinkSecurity: dlSec,
    downlinkSni: cfg.downlinkSni ?? '',
    downlinkFingerprint: cfg.downlinkFingerprint || 'chrome',
    downlinkAlpn: cfg.downlinkAlpn || 'h2,http/1.1',
    downlinkPublicKey: cfg.downlinkPublicKey ?? '',
    downlinkShortId: cfg.downlinkShortId ?? '',
    downlinkSpiderX: cfg.downlinkSpiderX ?? '/',
  };
}

function asObj(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

export function deriveForwardXhttpDraftFromInboundStream(
  prev: ForwardXhttpSubDraft,
  streamRaw: unknown,
  landingHost: string,
  landingPort: number,
): ForwardXhttpSubDraft {
  const stream =
    typeof streamRaw === 'string'
      ? (() => {
          try {
            return asObj(JSON.parse(streamRaw));
          } catch {
            return {};
          }
        })()
      : asObj(streamRaw);

  const rawXh = asObj(stream.xhttpSettings);
  const extra = asObj(rawXh.extra);
  const xh = { ...extra, ...rawXh };

  const rawMode = typeof xh.mode === 'string' ? xh.mode : '';
  const upMode: ForwardXhttpUpMode =
    rawMode === 'packet-up' ? 'packet-up' : 'stream-up';

  const secRaw = typeof stream.security === 'string' ? stream.security.toLowerCase() : 'reality';
  const dlSec: ForwardXhttpDownSecurity =
    secRaw === 'tls' || secRaw === 'none' ? secRaw : 'reality';

  const rl = asObj(stream.realitySettings);
  const rlInner = asObj(rl.settings);
  const serverNames = Array.isArray(rl.serverNames)
    ? rl.serverNames.filter((x): x is string => typeof x === 'string' && x.trim() !== '')
    : [];
  const shortIds = Array.isArray(rl.shortIds)
    ? rl.shortIds.filter((x): x is string => typeof x === 'string')
    : [];
  const targetStr =
    (typeof rl.target === 'string' && rl.target) ||
    (typeof rl.dest === 'string' && rl.dest) ||
    '';
  const targetHost = targetStr.includes(':') ? targetStr.split(':')[0] || '' : targetStr;

  const tls = asObj(stream.tlsSettings);
  const tlsInner = asObj(tls.settings);
  const alpnArr = Array.isArray(tls.alpn)
    ? tls.alpn.filter((x): x is string => typeof x === 'string' && x.trim() !== '')
    : [];

  const pubKey =
    (typeof rlInner.publicKey === 'string' && rlInner.publicKey) ||
    (typeof rl.publicKey === 'string' && rl.publicKey) ||
    '';
  const rlFp =
    (typeof rlInner.fingerprint === 'string' && rlInner.fingerprint) ||
    (typeof rl.fingerprint === 'string' && rl.fingerprint) ||
    'chrome';
  const tlsFp =
    (typeof tlsInner.fingerprint === 'string' && tlsInner.fingerprint) ||
    (typeof tls.fingerprint === 'string' && tls.fingerprint) ||
    'chrome';
  const sni =
    dlSec === 'tls'
      ? (typeof tls.serverName === 'string' ? tls.serverName : '')
      : (typeof rlInner.serverName === 'string' && rlInner.serverName) ||
        serverNames[0] ||
        targetHost;
  const spx =
    (typeof rlInner.spiderX === 'string' && rlInner.spiderX) ||
    (typeof rl.spiderX === 'string' && rl.spiderX) ||
    '/';
  const xhPath = typeof xh.path === 'string' && xh.path ? xh.path : '/';
  const xhHost = typeof xh.host === 'string' ? xh.host : '';
  const xhPad =
    typeof xh.xPaddingBytes === 'string' && xh.xPaddingBytes ? xh.xPaddingBytes : '100-1000';

  return {
    ...prev,
    enabled: true,
    uplinkMode: upMode,
    downlinkAddress: landingHost || prev.downlinkAddress,
    downlinkPort: landingPort > 0 ? String(landingPort) : prev.downlinkPort || '443',
    downlinkPath: xhPath,
    downlinkHost: xhHost,
    downlinkXPaddingBytes: xhPad,
    downlinkSecurity: dlSec,
    downlinkSni: sni,
    downlinkFingerprint: dlSec === 'tls' ? tlsFp : rlFp,
    downlinkAlpn: alpnArr.length > 0 ? alpnArr.join(',') : 'h2,http/1.1',
    downlinkPublicKey: pubKey,
    downlinkShortId: shortIds[0] ?? '',
    downlinkSpiderX: spx,
  };
}

export function validateForwardXhttpSubDraft(draft: ForwardXhttpSubDraft): string | null {
  if (!draft.enabled) return null;
  if (!draft.downlinkAddress.trim()) {
    return '启用 XHTTP 上下行分离时，请填写下行连接地址（如落地机直连 IP 或域名）';
  }
  const dlPort = Math.trunc(Number(draft.downlinkPort) || 0);
  if (dlPort < 1 || dlPort > 65535) {
    return 'XHTTP 下行端口必须在 1–65535 之间';
  }
  if (draft.downlinkSecurity === 'reality') {
    const pub = draft.downlinkPublicKey.trim();
    if (!pub || !/^[A-Za-z0-9_-]{43}$/.test(pub)) {
      return 'XHTTP 下行 REALITY 模式需填写有效的 43 字符 Base64URL 公钥';
    }
    const sid = draft.downlinkShortId.trim();
    if (sid && (sid.length > 16 || sid.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(sid))) {
      return 'XHTTP 下行 REALITY ShortId 必须为偶数位十六进制字符串（最多 16 个字符）';
    }
    const spx = draft.downlinkSpiderX.trim();
    if (spx && !spx.startsWith('/')) {
      return 'XHTTP 下行 SpiderX 必须以 / 开头';
    }
  }
  if (draft.uplinkPort.trim() !== '') {
    const upPort = Math.trunc(Number(draft.uplinkPort) || 0);
    if (upPort < 1 || upPort > 65535) {
      return 'XHTTP 上行覆盖端口必须在 1–65535 之间';
    }
  }
  if (draft.uplinkPublicKey.trim() !== '' && !/^[A-Za-z0-9_-]{43}$/.test(draft.uplinkPublicKey.trim())) {
    return 'XHTTP 上行覆盖 REALITY 公钥必须为 43 字符 Base64URL 格式';
  }
  const upSid = draft.uplinkShortId.trim();
  if (upSid && (upSid.length > 16 || upSid.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(upSid))) {
    return 'XHTTP 上行覆盖 REALITY ShortId 必须为偶数位十六进制字符串（最多 16 个字符）';
  }
  const upSpx = draft.uplinkSpiderX.trim();
  if (upSpx && !upSpx.startsWith('/')) {
    return 'XHTTP 上行覆盖 SpiderX 必须以 / 开头';
  }
  return null;
}

export function serializeForwardXhttpSubDraft(
  draft: ForwardXhttpSubDraft,
  hadPreviousConfig: boolean,
): ForwardXhttpSubConfig | undefined {
  if (!draft.enabled) {
    if (!hadPreviousConfig) {
      return undefined;
    }
    return {
      enabled: false,
      downlinkAddress: '',
      downlinkPort: 443,
      downlinkSecurity: 'reality',
    };
  }
  const upPort = draft.uplinkPort.trim() ? Math.trunc(Number(draft.uplinkPort) || 0) : 0;
  const dlPort = Math.trunc(Number(draft.downlinkPort) || 443);
  return {
    enabled: true,
    ...(draft.uplinkAddress.trim() ? { uplinkAddress: draft.uplinkAddress.trim() } : {}),
    ...(upPort > 0 ? { uplinkPort: upPort } : {}),
    ...(draft.uplinkMode ? { uplinkMode: draft.uplinkMode } : {}),
    ...(draft.uplinkPath.trim() ? { uplinkPath: draft.uplinkPath.trim() } : {}),
    ...(draft.uplinkHost.trim() ? { uplinkHost: draft.uplinkHost.trim() } : {}),
    ...(draft.uplinkXPaddingBytes.trim()
      ? { uplinkXPaddingBytes: draft.uplinkXPaddingBytes.trim() }
      : {}),
    ...(draft.uplinkSecurity ? { uplinkSecurity: draft.uplinkSecurity } : {}),
    ...(draft.uplinkSni.trim() ? { uplinkSni: draft.uplinkSni.trim() } : {}),
    ...(draft.uplinkFingerprint.trim()
      ? { uplinkFingerprint: draft.uplinkFingerprint.trim() }
      : {}),
    ...(draft.uplinkAlpn.trim() ? { uplinkAlpn: draft.uplinkAlpn.trim() } : {}),
    ...(draft.uplinkPublicKey.trim() ? { uplinkPublicKey: draft.uplinkPublicKey.trim() } : {}),
    ...(draft.uplinkShortId.trim() ? { uplinkShortId: draft.uplinkShortId.trim() } : {}),
    ...(draft.uplinkSpiderX.trim() ? { uplinkSpiderX: draft.uplinkSpiderX.trim() } : {}),
    downlinkAddress: draft.downlinkAddress.trim(),
    downlinkPort: dlPort,
    ...(draft.downlinkPath.trim() ? { downlinkPath: draft.downlinkPath.trim() } : {}),
    ...(draft.downlinkHost.trim() ? { downlinkHost: draft.downlinkHost.trim() } : {}),
    ...(draft.downlinkXPaddingBytes.trim()
      ? { downlinkXPaddingBytes: draft.downlinkXPaddingBytes.trim() }
      : {}),
    downlinkSecurity: draft.downlinkSecurity,
    ...(draft.downlinkSni.trim() ? { downlinkSni: draft.downlinkSni.trim() } : {}),
    ...(draft.downlinkFingerprint.trim()
      ? { downlinkFingerprint: draft.downlinkFingerprint.trim() }
      : {}),
    ...(draft.downlinkAlpn.trim() ? { downlinkAlpn: draft.downlinkAlpn.trim() } : {}),
    ...(draft.downlinkPublicKey.trim()
      ? { downlinkPublicKey: draft.downlinkPublicKey.trim() }
      : {}),
    ...(draft.downlinkShortId.trim() ? { downlinkShortId: draft.downlinkShortId.trim() } : {}),
    ...(draft.downlinkSpiderX.trim() ? { downlinkSpiderX: draft.downlinkSpiderX.trim() } : {}),
  };
}

export interface ForwardXhttpSubSectionProps {
  draft: ForwardXhttpSubDraft;
  onChange: (next: ForwardXhttpSubDraft) => void;
  onAutoFillFromTarget: () => void;
  autoFillLoading?: boolean;
  canAutoFillFromTarget: boolean;
  relayHostHint: string;
  relayPortHint: string;
}

export function ForwardXhttpSubSection({
  draft,
  onChange,
  onAutoFillFromTarget,
  autoFillLoading = false,
  canAutoFillFromTarget,
  relayHostHint,
  relayPortHint,
}: ForwardXhttpSubSectionProps) {
  const patch = (partial: Partial<ForwardXhttpSubDraft>) => {
    onChange({ ...draft, ...partial });
  };

  return (
    <InnerTile className="space-y-3 p-3.5">
      <div className="flex items-center justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
              XHTTP 上下行分离（订阅 downloadSettings）
            </span>
            <Badge tone={draft.enabled ? 'green' : 'neutral'}>
              {draft.enabled ? '已开启' : '未启用'}
            </Badge>
          </div>
          <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
            上行走中转或 CDN、下行直连落地机；导出订阅自动生成标准 extra.downloadSettings，可自由定制前后端 XHTTP 与 REALITY / TLS 参数
          </div>
        </div>
        <Switch
          checked={draft.enabled}
          aria-label="启用转发 XHTTP 上下行分离"
          onCheckedChange={(checked) => {
            patch({ enabled: checked });
            if (checked && !draft.downlinkAddress.trim() && canAutoFillFromTarget) {
              onAutoFillFromTarget();
            }
          }}
        />
      </div>

      {draft.enabled ? (
        <div className="space-y-3 pt-1">
          {canAutoFillFromTarget ? (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] px-3 py-2">
              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                可从目标入站一键带入直连地址与 REALITY / TLS 参数，带入后仍可自由修改
              </span>
              <Button
                type="button"
                size="sm"
                variant="secondary"
                disabled={autoFillLoading}
                onClick={onAutoFillFromTarget}
              >
                <Sparkles className="h-3.5 w-3.5" />
                {autoFillLoading ? '读取中…' : '从目标入站带入下行参数'}
              </Button>
            </div>
          ) : null}

          <div className="space-y-2.5 rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-3">
            <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
              后端（下行链路 downloadSettings · 直连落地）
            </div>

            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
              <label className="block space-y-1 sm:col-span-2">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行连接地址 Address（落地直连 IP / 域名）*
                </span>
                <Input
                  aria-label="转发 XHTTP 下行地址"
                  value={draft.downlinkAddress}
                  onChange={(e) => patch({ downlinkAddress: e.target.value })}
                  placeholder="203.0.113.20 或 direct.example.com"
                  className="font-mono text-xs"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行端口 Port *
                </span>
                <Input
                  type="number"
                  min={1}
                  max={65535}
                  aria-label="转发 XHTTP 下行端口"
                  value={draft.downlinkPort}
                  onChange={(e) => patch({ downlinkPort: e.target.value })}
                  className="font-mono text-xs tabular-nums"
                />
              </label>
            </div>

            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2 lg:grid-cols-4">
              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行 Path（留空同上行）
                </span>
                <Input
                  aria-label="转发 XHTTP 下行 Path"
                  value={draft.downlinkPath}
                  onChange={(e) => patch({ downlinkPath: e.target.value })}
                  placeholder="/xhttp"
                  className="font-mono text-xs"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行 Host（可选）
                </span>
                <Input
                  aria-label="转发 XHTTP 下行 Host"
                  value={draft.downlinkHost}
                  onChange={(e) => patch({ downlinkHost: e.target.value })}
                  placeholder="可选"
                  className="font-mono text-xs"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行 Padding（xPaddingBytes）
                </span>
                <Input
                  aria-label="转发 XHTTP 下行 Padding"
                  value={draft.downlinkXPaddingBytes}
                  onChange={(e) => patch({ downlinkXPaddingBytes: e.target.value })}
                  placeholder="100-1000"
                  className="font-mono text-xs"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  下行安全模式 Security
                </span>
                <NativeSelect
                  aria-label="转发 XHTTP 下行安全模式"
                  value={draft.downlinkSecurity}
                  onChange={(e) =>
                    patch({ downlinkSecurity: e.target.value as ForwardXhttpDownSecurity })
                  }
                >
                  <option value="reality">REALITY</option>
                  <option value="tls">TLS</option>
                  <option value="none">无加密 (none)</option>
                </NativeSelect>
              </label>
            </div>

            {draft.downlinkSecurity === 'reality' ? (
              <div className="space-y-2.5">
                <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      下行 REALITY 公钥 PublicKey *
                    </span>
                    <Input
                      aria-label="转发 XHTTP 下行 REALITY 公钥"
                      value={draft.downlinkPublicKey}
                      onChange={(e) => patch({ downlinkPublicKey: e.target.value })}
                      placeholder="43 字符 Base64URL 公钥"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      下行 REALITY SNI（serverName）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 下行 REALITY SNI"
                      value={draft.downlinkSni}
                      onChange={(e) => patch({ downlinkSni: e.target.value })}
                      placeholder="www.cloudflare.com"
                      className="font-mono text-xs"
                    />
                  </label>
                </div>
                <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      下行 ShortId（单个 hex）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 下行 REALITY ShortId"
                      value={draft.downlinkShortId}
                      onChange={(e) => patch({ downlinkShortId: e.target.value })}
                      placeholder="a1b2"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      下行浏览器指纹 Fingerprint
                    </span>
                    <NativeSelect
                      aria-label="转发 XHTTP 下行 REALITY 指纹"
                      value={draft.downlinkFingerprint}
                      onChange={(e) => patch({ downlinkFingerprint: e.target.value })}
                    >
                      {REALITY_FINGERPRINT_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      下行 SpiderX（可选）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 下行 SpiderX"
                      value={draft.downlinkSpiderX}
                      onChange={(e) => patch({ downlinkSpiderX: e.target.value })}
                      placeholder="/"
                      className="font-mono text-xs"
                    />
                  </label>
                </div>
              </div>
            ) : null}

            {draft.downlinkSecurity === 'tls' ? (
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                <label className="block space-y-1">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                    下行 TLS SNI
                  </span>
                  <Input
                    aria-label="转发 XHTTP 下行 TLS SNI"
                    value={draft.downlinkSni}
                    onChange={(e) => patch({ downlinkSni: e.target.value })}
                    placeholder="dl.example.com"
                    className="font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                    下行 TLS 指纹
                  </span>
                  <NativeSelect
                    aria-label="转发 XHTTP 下行 TLS 指纹"
                    value={draft.downlinkFingerprint}
                    onChange={(e) => patch({ downlinkFingerprint: e.target.value })}
                  >
                    {TLS_FINGERPRINT_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </NativeSelect>
                </label>
                <label className="block space-y-1">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                    下行 ALPN
                  </span>
                  <Input
                    aria-label="转发 XHTTP 下行 TLS ALPN"
                    value={draft.downlinkAlpn}
                    onChange={(e) => patch({ downlinkAlpn: e.target.value })}
                    placeholder="h2,http/1.1"
                    className="font-mono text-xs"
                  />
                </label>
              </div>
            ) : null}
          </div>

          <div className="space-y-2.5 rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label className="block space-y-1">
                <span className="text-[11px] font-semibold text-[color:var(--xmb-text)]">
                  前端（上行链路 · XHTTP 传输模式 Mode）
                </span>
                <NativeSelect
                  aria-label="转发 XHTTP 上行模式"
                  value={draft.uplinkMode}
                  onChange={(e) => patch({ uplinkMode: e.target.value as ForwardXhttpUpMode })}
                >
                  <option value="stream-up">stream-up（流式上行，上下行分离推荐）</option>
                  <option value="packet-up">packet-up（分包上行，兼容 CDN）</option>
                  <option value="auto">auto（自动协商）</option>
                  <option value="">继承目标入站模式</option>
                </NativeSelect>
              </label>

              <button
                type="button"
                onClick={() => patch({ uplinkOpen: !draft.uplinkOpen })}
                className="flex items-center gap-1 text-xs font-medium text-[color:var(--xmb-inbound)] hover:underline cursor-pointer"
              >
                <span>自定义上行地址 / Path / REALITY / TLS 参数（可选）</span>
                <ChevronDown
                  className={`h-3.5 w-3.5 transition-transform ${
                    draft.uplinkOpen ? 'rotate-180' : ''
                  }`}
                />
              </button>
            </div>

            {draft.uplinkOpen ? (
              <div className="space-y-2.5 border-t border-[color:var(--xmb-border-subtle)] pt-2.5">
                <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                  <label className="block space-y-1 sm:col-span-2">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行连接地址覆盖（留空默认用中转入口 {relayHostHint || '对外地址'}）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 上行地址覆盖"
                      value={draft.uplinkAddress}
                      onChange={(e) => patch({ uplinkAddress: e.target.value })}
                      placeholder={relayHostHint || '留空跟随中转入口地址'}
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行端口覆盖（留空用监听端口）
                    </span>
                    <Input
                      type="number"
                      min={1}
                      max={65535}
                      aria-label="转发 XHTTP 上行端口覆盖"
                      value={draft.uplinkPort}
                      onChange={(e) => patch({ uplinkPort: e.target.value })}
                      placeholder={relayPortHint || '留空跟随监听端口'}
                      className="font-mono text-xs tabular-nums"
                    />
                  </label>
                </div>

                <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2 lg:grid-cols-4">
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行 Path 覆盖（留空继承）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 上行 Path"
                      value={draft.uplinkPath}
                      onChange={(e) => patch({ uplinkPath: e.target.value })}
                      placeholder="留空继承目标入站"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行 Host 覆盖（可选）
                    </span>
                    <Input
                      aria-label="转发 XHTTP 上行 Host"
                      value={draft.uplinkHost}
                      onChange={(e) => patch({ uplinkHost: e.target.value })}
                      placeholder="cdn.example.com"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行 Padding 覆盖
                    </span>
                    <Input
                      aria-label="转发 XHTTP 上行 Padding"
                      value={draft.uplinkXPaddingBytes}
                      onChange={(e) => patch({ uplinkXPaddingBytes: e.target.value })}
                      placeholder="留空继承，如 100-1000"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      上行安全模式
                    </span>
                    <NativeSelect
                      aria-label="转发 XHTTP 上行安全模式"
                      value={draft.uplinkSecurity}
                      onChange={(e) =>
                        patch({ uplinkSecurity: e.target.value as ForwardXhttpUpSecurity })
                      }
                    >
                      <option value="">继承目标入站</option>
                      <option value="reality">REALITY（自定义覆盖）</option>
                      <option value="tls">TLS（如上行套 CDN）</option>
                      <option value="none">无加密 (none)</option>
                    </NativeSelect>
                  </label>
                </div>

                {draft.uplinkSecurity === 'tls' ? (
                  <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 TLS SNI
                      </span>
                      <Input
                        aria-label="转发 XHTTP 上行 TLS SNI"
                        value={draft.uplinkSni}
                        onChange={(e) => patch({ uplinkSni: e.target.value })}
                        placeholder="cdn.example.com"
                        className="font-mono text-xs"
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 TLS 指纹
                      </span>
                      <NativeSelect
                        aria-label="转发 XHTTP 上行 TLS 指纹"
                        value={draft.uplinkFingerprint}
                        onChange={(e) => patch({ uplinkFingerprint: e.target.value })}
                      >
                        <option value="">继承 / 默认</option>
                        {TLS_FINGERPRINT_OPTIONS.filter((o) => o.value !== '').map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </NativeSelect>
                    </label>
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 ALPN
                      </span>
                      <Input
                        aria-label="转发 XHTTP 上行 TLS ALPN"
                        value={draft.uplinkAlpn}
                        onChange={(e) => patch({ uplinkAlpn: e.target.value })}
                        placeholder="h2,http/1.1"
                        className="font-mono text-xs"
                      />
                    </label>
                  </div>
                ) : null}

                {draft.uplinkSecurity === '' || draft.uplinkSecurity === 'reality' ? (
                  <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2 lg:grid-cols-4">
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 REALITY SNI 覆盖
                      </span>
                      <Input
                        aria-label="转发 XHTTP 上行 REALITY SNI"
                        value={draft.uplinkSni}
                        onChange={(e) => patch({ uplinkSni: e.target.value })}
                        placeholder="留空继承"
                        className="font-mono text-xs"
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 REALITY 公钥覆盖
                      </span>
                      <Input
                        aria-label="转发 XHTTP 上行 REALITY 公钥"
                        value={draft.uplinkPublicKey}
                        onChange={(e) => patch({ uplinkPublicKey: e.target.value })}
                        placeholder="留空继承"
                        className="font-mono text-xs"
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行 ShortId 覆盖
                      </span>
                      <Input
                        aria-label="转发 XHTTP 上行 REALITY ShortId"
                        value={draft.uplinkShortId}
                        onChange={(e) => patch({ uplinkShortId: e.target.value })}
                        placeholder="留空继承"
                        className="font-mono text-xs"
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        上行指纹覆盖
                      </span>
                      <NativeSelect
                        aria-label="转发 XHTTP 上行 REALITY 指纹"
                        value={draft.uplinkFingerprint}
                        onChange={(e) => patch({ uplinkFingerprint: e.target.value })}
                      >
                        <option value="">留空继承</option>
                        {REALITY_FINGERPRINT_OPTIONS.map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </NativeSelect>
                    </label>
                  </div>
                ) : null}
              </div>
            ) : null}
          </div>
        </div>
      ) : null}
    </InnerTile>
  );
}
