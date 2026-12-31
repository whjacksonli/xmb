import { ChevronDown, Radar, Sparkles } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import type { RealityScanResult } from '@/generated/zod';
import { DEFAULT_REALITY_HOST, DEFAULT_REALITY_TARGET } from '@/lib/xray/stream-defaults';
import type { TlsFingerprint, UtlsFingerprint } from '@/schemas/protocols/security/tls';
import { REALITY_FINGERPRINT_OPTIONS, TLS_FINGERPRINT_OPTIONS } from './inboundTransportDraft';
import { mergeRealityTargetServerNames, type LimitFallbackDraft } from './inboundDrawerForm';

export interface InboundSecurityStepProps {
  protocol: string;
  isLocalNode: boolean;
  ssMethod: string;
  security: string;
  onSecurityChange: (val: string) => void;
  inlineScanQuery: string;
  onInlineScanQueryChange: (val: string) => void;
  inlineScanning: boolean;
  inlineScanResults: RealityScanResult[];
  onInlineRealityScan: () => void;
  realityTarget: string;
  onRealityTargetChange: (val: string) => void;
  realityServerNames: string;
  onRealityServerNamesChange: (val: string) => void;
  realityPrivateKey: string;
  onRealityPrivateKeyChange: (val: string) => void;
  realityPublicKey: string;
  onRealityPublicKeyChange: (val: string) => void;
  realityShortIds: string;
  onRealityShortIdsChange: (val: string) => void;
  realityFingerprint: UtlsFingerprint;
  onRealityFingerprintChange: (val: UtlsFingerprint) => void;
  genKeyLoading: boolean;
  onGenerateRealityKeys: (silentToast: boolean) => void;
  limitFallbackOpen: boolean;
  onToggleLimitFallbackOpen: () => void;
  limitFallbackUpload: LimitFallbackDraft;
  onLimitFallbackUploadChange: (patch: Partial<LimitFallbackDraft>) => void;
  limitFallbackDownload: LimitFallbackDraft;
  onLimitFallbackDownloadChange: (patch: Partial<LimitFallbackDraft>) => void;
  tlsServerName: string;
  onTlsServerNameChange: (val: string) => void;
  tlsFingerprint: TlsFingerprint;
  onTlsFingerprintChange: (val: TlsFingerprint) => void;
  tlsCertFile: string;
  onTlsCertFileChange: (val: string) => void;
  tlsKeyFile: string;
  onTlsKeyFileChange: (val: string) => void;
  tlsCertPin: string;
  onTlsCertPinChange: (val: string) => void;
  tlsVerifyCertByName: string;
  onTlsVerifyCertByNameChange: (val: string) => void;
}

export function InboundSecurityStep({
  protocol,
  isLocalNode,
  ssMethod,
  security,
  onSecurityChange,
  inlineScanQuery,
  onInlineScanQueryChange,
  inlineScanning,
  inlineScanResults,
  onInlineRealityScan,
  realityTarget,
  onRealityTargetChange,
  realityServerNames,
  onRealityServerNamesChange,
  realityPrivateKey,
  onRealityPrivateKeyChange,
  realityPublicKey,
  onRealityPublicKeyChange,
  realityShortIds,
  onRealityShortIdsChange,
  realityFingerprint,
  onRealityFingerprintChange,
  genKeyLoading,
  onGenerateRealityKeys,
  limitFallbackOpen,
  onToggleLimitFallbackOpen,
  limitFallbackUpload,
  onLimitFallbackUploadChange,
  limitFallbackDownload,
  onLimitFallbackDownloadChange,
  tlsServerName,
  onTlsServerNameChange,
  tlsFingerprint,
  onTlsFingerprintChange,
  tlsCertFile,
  onTlsCertFileChange,
  tlsKeyFile,
  onTlsKeyFileChange,
  tlsCertPin,
  onTlsCertPinChange,
  tlsVerifyCertByName,
  onTlsVerifyCertByNameChange,
}: InboundSecurityStepProps) {
  return (
    <div className="space-y-4">
      {protocol === 'shadowsocks' ? (
        <div className="xmb-inner p-4 text-xs text-[color:var(--xmb-text-muted)]">
          Shadowsocks 已自带 AEAD 传输加密（{ssMethod}），无需外层 TLS / REALITY。
        </div>
      ) : (
        <div className="xmb-inner space-y-3 p-3.5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
              传输层安全模式
            </span>
            {protocol !== 'hysteria' ? (
              <div className="flex items-center gap-1.5">
                {(
                  [
                    ['none', '无加密'],
                    ['tls', 'TLS'],
                    ...(protocol === 'vless' || protocol === 'trojan'
                      ? ([['reality', 'REALITY']] as const)
                      : []),
                  ] as const
                ).map(([val, label]) => (
                  <button
                    key={val}
                    type="button"
                    onClick={() => onSecurityChange(val)}
                    className={`rounded-full px-2.5 py-0.5 text-xs font-medium cursor-pointer ${
                      security === val
                        ? 'bg-[color:var(--xmb-inbound)] text-white'
                        : 'bg-[color:var(--xmb-card)] text-[color:var(--xmb-text-muted)]'
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            ) : (
              <span className="text-xs text-[color:var(--xmb-text-muted)]">
                Hysteria2 强制启用 TLS
              </span>
            )}
          </div>

          {security === 'reality' && protocol !== 'hysteria' ? (
            <div className="space-y-3 pt-1">
              <div className="rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2.5 space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-[color:var(--xmb-text)]">
                    从当前节点就近探测 REALITY 伪装目标
                  </span>
                  <div className="flex items-center gap-1.5">
                    <Input
                      value={inlineScanQuery}
                      onChange={(e) => onInlineScanQueryChange(e.target.value)}
                      placeholder="留空扫推荐预设，或输入域名"
                      aria-label="候选探测域名"
                      className="h-7 w-44 text-xs"
                    />
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      disabled={inlineScanning}
                      onClick={onInlineRealityScan}
                    >
                      <Radar className={`h-3.5 w-3.5 ${inlineScanning ? 'animate-spin' : ''}`} />
                      {inlineScanning ? '探测中…' : '本节点探测'}
                    </Button>
                  </div>
                </div>

                {inlineScanResults.length > 0 ? (
                  <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
                    {inlineScanResults.map((item) => {
                      const rawSans =
                        Array.isArray(item.serverNames) && item.serverNames.length > 0
                          ? item.serverNames
                          : [item.host];
                      const sans = mergeRealityTargetServerNames(item.target, rawSans).slice(0, 3);
                      return (
                        <button
                          key={item.target}
                          type="button"
                          onClick={() => {
                            onRealityTargetChange(item.target);
                            onRealityServerNamesChange(sans.join(','));
                            if (!realityPrivateKey.trim()) {
                              onGenerateRealityKeys(true);
                            }
                          }}
                          className="flex items-center justify-between rounded-md border border-[color:var(--xmb-border-subtle)] px-2.5 py-1.5 text-left text-xs hover:border-[color:var(--xmb-inbound)] cursor-pointer"
                        >
                          <span className="truncate font-mono">{item.target}</span>
                          <Badge tone="green">{item.latencyMs} ms · 选用</Badge>
                        </button>
                      );
                    })}
                  </div>
                ) : null}
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    伪装目标 Target (host:port)
                  </span>
                  <Input
                    value={realityTarget}
                    onChange={(e) => onRealityTargetChange(e.target.value)}
                    placeholder={DEFAULT_REALITY_TARGET}
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    允许 SNI（逗号分隔）
                  </span>
                  <Input
                    value={realityServerNames}
                    onChange={(e) => onRealityServerNamesChange(e.target.value)}
                    placeholder={DEFAULT_REALITY_HOST}
                  />
                </label>
              </div>

              <div className="flex items-center justify-between">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">X25519 密钥对</span>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  disabled={genKeyLoading}
                  onClick={() => onGenerateRealityKeys(false)}
                >
                  <Sparkles className="h-3.5 w-3.5" />
                  {genKeyLoading ? '生成中…' : '一键生成密钥对'}
                </Button>
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    私钥 PrivateKey *
                  </span>
                  <Input
                    value={realityPrivateKey}
                    onChange={(e) => onRealityPrivateKeyChange(e.target.value)}
                    className="font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    公钥 PublicKey *
                  </span>
                  <Input
                    value={realityPublicKey}
                    onChange={(e) => onRealityPublicKeyChange(e.target.value)}
                    className="font-mono text-xs"
                  />
                </label>
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    ShortIds（逗号分隔 hex）
                  </span>
                  <Input
                    value={realityShortIds}
                    onChange={(e) => onRealityShortIdsChange(e.target.value)}
                    className="font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    浏览器指纹模拟（uTLS Fingerprint）
                  </span>
                  <NativeSelect
                    aria-label="REALITY uTLS 浏览器指纹"
                    value={realityFingerprint}
                    onChange={(e) => onRealityFingerprintChange(e.target.value as UtlsFingerprint)}
                  >
                    {REALITY_FINGERPRINT_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </NativeSelect>
                </label>
              </div>

              <div className="rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2.5 space-y-2.5">
                <button
                  type="button"
                  onClick={onToggleLimitFallbackOpen}
                  className="flex w-full items-center justify-between text-left text-xs font-medium text-[color:var(--xmb-text)] cursor-pointer"
                >
                  <span>Fallbacks 限制（REALITY 探测回落流量限速）</span>
                  <ChevronDown
                    className={`h-4 w-4 text-[color:var(--xmb-text-muted)] transition-transform ${
                      limitFallbackOpen ? 'rotate-180' : ''
                    }`}
                  />
                </button>

                {limitFallbackOpen ? (
                  <div className="space-y-3 pt-1">
                    <p className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      限制非代理连接转发到伪装目标网站的速率，防止服务器带宽被扫描器盗用（0 表示不限速）。
                    </p>

                    <div className="space-y-1.5">
                      <div className="text-xs font-medium text-[color:var(--xmb-text)]">
                        限制 Fallback 上传
                      </div>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            全速阈值 afterBytes (B)
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 上传全速阈值"
                            value={limitFallbackUpload.afterBytes}
                            onChange={(e) =>
                              onLimitFallbackUploadChange({ afterBytes: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            速率上限 bytesPerSec (B/s)
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 上传速率上限"
                            value={limitFallbackUpload.bytesPerSec}
                            onChange={(e) =>
                              onLimitFallbackUploadChange({ bytesPerSec: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            突发速率 burstBytesPerSec
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 上传突发速率"
                            value={limitFallbackUpload.burstBytesPerSec}
                            onChange={(e) =>
                              onLimitFallbackUploadChange({ burstBytesPerSec: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                      </div>
                    </div>

                    <div className="space-y-1.5">
                      <div className="text-xs font-medium text-[color:var(--xmb-text)]">
                        限制 Fallback 下载
                      </div>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            全速阈值 afterBytes (B)
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 下载全速阈值"
                            value={limitFallbackDownload.afterBytes}
                            onChange={(e) =>
                              onLimitFallbackDownloadChange({ afterBytes: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            速率上限 bytesPerSec (B/s)
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 下载速率上限"
                            value={limitFallbackDownload.bytesPerSec}
                            onChange={(e) =>
                              onLimitFallbackDownloadChange({ bytesPerSec: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                        <label className="block space-y-0.5">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            突发速率 burstBytesPerSec
                          </span>
                          <Input
                            type="number"
                            min={0}
                            aria-label="Fallback 下载突发速率"
                            value={limitFallbackDownload.burstBytesPerSec}
                            onChange={(e) =>
                              onLimitFallbackDownloadChange({ burstBytesPerSec: e.target.value })
                            }
                            className="h-8 tabular-nums text-xs"
                          />
                        </label>
                      </div>
                    </div>
                  </div>
                ) : null}
              </div>
            </div>
          ) : null}

          {security === 'tls' || protocol === 'hysteria' ? (
            <div className="space-y-3 pt-1">
              <p className="text-[11px] leading-relaxed text-[color:var(--xmb-text-muted)]">
                {isLocalNode
                  ? '填写主控本机上的 TLS 证书与私钥绝对路径，以及客户端连接时使用的 SNI 域名。'
                  : '被控节点请填写该被控 VPS 本机上的证书与私钥绝对路径（例如在被控端通过 acme.sh 自动申请续期的路径）以及对应的 SNI 域名。'}
              </p>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">SNI 域名</span>
                  <Input
                    aria-label="TLS SNI 域名"
                    value={tlsServerName}
                    onChange={(e) => onTlsServerNameChange(e.target.value)}
                    placeholder="node.example.com"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    客户端浏览器指纹（uTLS Fingerprint）
                  </span>
                  <NativeSelect
                    aria-label="TLS uTLS 浏览器指纹"
                    value={tlsFingerprint}
                    onChange={(e) => onTlsFingerprintChange(e.target.value as TlsFingerprint)}
                  >
                    {TLS_FINGERPRINT_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </NativeSelect>
                </label>
              </div>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    节点本机证书路径（certificateFile）
                  </span>
                  <Input
                    aria-label="节点证书路径"
                    value={tlsCertFile}
                    onChange={(e) => onTlsCertFileChange(e.target.value)}
                    placeholder="/etc/ssl/cert.pem"
                    className="font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    节点本机私钥路径（keyFile）
                  </span>
                  <Input
                    aria-label="节点私钥路径"
                    value={tlsKeyFile}
                    onChange={(e) => onTlsKeyFileChange(e.target.value)}
                    placeholder="/etc/ssl/key.pem"
                    className="font-mono text-xs"
                  />
                </label>
              </div>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    证书 SHA-256 指纹固定（pinSHA256，可选）
                  </span>
                  <Input
                    aria-label="TLS 证书 SHA-256 指纹"
                    value={tlsCertPin}
                    onChange={(e) => onTlsCertPinChange(e.target.value)}
                    placeholder="自签证书可填 hex/base64 指纹，正规证书留空"
                    className="font-mono text-xs"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    按名称校验证书（vcn，可选）
                  </span>
                  <Input
                    aria-label="按名称校验证书 vcn"
                    value={tlsVerifyCertByName}
                    onChange={(e) => onTlsVerifyCertByNameChange(e.target.value)}
                    placeholder="留空默认按 SNI 校验"
                  />
                </label>
              </div>
            </div>
          ) : null}
        </div>
      )}
    </div>
  );
}
