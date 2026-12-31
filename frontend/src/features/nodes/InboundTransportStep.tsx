import { ChevronDown, Plus, Sparkles, Trash2 } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { xhttpUplinkMethods, type XHttpMode } from '@/schemas/protocols/stream/xhttp';
import type { BbrProfile } from '@/schemas/protocols/stream/finalmask';
import type { TlsFingerprint, UtlsFingerprint } from '@/schemas/protocols/security/tls';
import { RandomUtil } from '@/utils';
import {
  deriveXhttpDownloadFromInbound,
  nextHeaderRowKey,
  REALITY_FINGERPRINT_OPTIONS,
  TLS_FINGERPRINT_OPTIONS,
  type HeaderDraftRow,
  type HttpUpgradeTransportDraft,
  type HysteriaCongestionPick,
  type HysteriaTransportDraft,
  type XhttpDownloadDraft,
  type XhttpDownloadSecurity,
  type XhttpTransportDraft,
} from './inboundTransportDraft';

export interface SiblingXhttpCandidate {
  id: number;
  remark?: string;
  tag?: string;
  port?: number;
  streamSettings?: unknown;
}

const NETWORKS = [
  { value: 'tcp', label: 'TCP (RAW)' },
  { value: 'xhttp', label: 'XHTTP (SplitHTTP)' },
  { value: 'ws', label: 'WebSocket (WS)' },
  { value: 'grpc', label: 'gRPC' },
  { value: 'httpupgrade', label: 'HTTPUpgrade' },
] as const;

const XHTTP_MODES: ReadonlyArray<{ value: XHttpMode; label: string }> = [
  { value: 'auto', label: 'auto（自动协商，推荐）' },
  { value: 'packet-up', label: 'packet-up（分包上行，兼容 CDN）' },
  { value: 'stream-up', label: 'stream-up（流式上行，支持上下行分离）' },
  { value: 'stream-one', label: 'stream-one（单连接双向流，不可上下行分离）' },
];

const PLACEMENT_OPTIONS = [
  { value: '', label: '默认 (自动)' },
  { value: 'path', label: 'Path (路径)' },
  { value: 'query', label: 'Query (查询参数)' },
  { value: 'header', label: 'Header (请求头)' },
  { value: 'cookie', label: 'Cookie' },
] as const;

interface HeaderRowsEditorProps {
  label: string;
  rows: HeaderDraftRow[];
  onChange: (next: HeaderDraftRow[]) => void;
}

function HeaderRowsEditor({ label, rows, onChange }: HeaderRowsEditorProps) {
  const handleAdd = () => {
    onChange([...rows, { rowKey: nextHeaderRowKey(), name: '', value: '' }]);
  };

  const handlePatch = (rowKey: string, patch: Partial<HeaderDraftRow>) => {
    onChange(rows.map((r) => (r.rowKey === rowKey ? { ...r, ...patch } : r)));
  };

  const handleRemove = (rowKey: string) => {
    onChange(rows.filter((r) => r.rowKey !== rowKey));
  };

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium text-[color:var(--xmb-text)]">{label}</span>
        <Button type="button" variant="secondary" size="sm" onClick={handleAdd}>
          <Plus className="h-3.5 w-3.5" />
          添加请求头
        </Button>
      </div>
      {rows.length === 0 ? (
        <p className="text-[11px] text-[color:var(--xmb-text-muted)]">
          未设置额外 HTTP 请求头（Host 头请在上方专用字段填写）。
        </p>
      ) : (
        <div className="space-y-1.5">
          {rows.map((row, idx) => (
            <div key={row.rowKey} className="flex items-center gap-2">
              <Input
                aria-label={`请求头 ${idx + 1} 名称`}
                value={row.name}
                onChange={(e) => handlePatch(row.rowKey, { name: e.target.value })}
                placeholder="Header 名称，如 User-Agent"
                className="h-8 flex-1 text-xs"
              />
              <Input
                aria-label={`请求头 ${idx + 1} 值`}
                value={row.value}
                onChange={(e) => handlePatch(row.rowKey, { value: e.target.value })}
                placeholder="Header 值"
                className="h-8 flex-1 text-xs"
              />
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="h-8 w-8 shrink-0"
                aria-label={`删除请求头 ${idx + 1}`}
                onClick={() => handleRemove(row.rowKey)}
              >
                <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
              </Button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

export interface InboundTransportStepProps {
  protocol: string;
  network: string;
  onNetworkChange: (next: string) => void;
  wsPath: string;
  onWsPathChange: (next: string) => void;
  wsHost: string;
  onWsHostChange: (next: string) => void;
  grpcServiceName: string;
  onGrpcServiceNameChange: (next: string) => void;
  httpUpgradeDraft: HttpUpgradeTransportDraft;
  onHttpUpgradeDraftChange: (next: HttpUpgradeTransportDraft) => void;
  xhttpDraft: XhttpTransportDraft;
  onXhttpDraftChange: (next: XhttpTransportDraft) => void;
  hysteriaDraft: HysteriaTransportDraft;
  onHysteriaDraftChange: (next: HysteriaTransportDraft) => void;
  siblingXhttpInbounds: SiblingXhttpCandidate[];
  nodeAddressHint?: string;
  onFillCurrentInboundDownload?: () => void;
}

export function InboundTransportStep({
  protocol,
  network,
  onNetworkChange,
  wsPath,
  onWsPathChange,
  wsHost,
  onWsHostChange,
  grpcServiceName,
  onGrpcServiceNameChange,
  httpUpgradeDraft,
  onHttpUpgradeDraftChange,
  xhttpDraft,
  onXhttpDraftChange,
  hysteriaDraft,
  onHysteriaDraftChange,
  siblingXhttpInbounds,
  nodeAddressHint = '',
  onFillCurrentInboundDownload,
}: InboundTransportStepProps) {
  const patchHy = (patch: Partial<HysteriaTransportDraft>) => {
    onHysteriaDraftChange({ ...hysteriaDraft, ...patch });
  };

  const patchXhttp = (patch: Partial<XhttpTransportDraft>) => {
    onXhttpDraftChange({ ...xhttpDraft, ...patch });
  };

  const patchXhttpDownload = (patch: Partial<XhttpDownloadDraft>) => {
    onXhttpDraftChange({
      ...xhttpDraft,
      download: { ...xhttpDraft.download, ...patch },
    });
  };

  const patchHu = (patch: Partial<HttpUpgradeTransportDraft>) => {
    onHttpUpgradeDraftChange({ ...httpUpgradeDraft, ...patch });
  };

  if (protocol === 'hysteria') {
    return (
      <div className="space-y-4">
        <div className="xmb-inner space-y-3 p-3.5">
          <div className="flex items-center justify-between gap-3">
            <div>
              <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
                端口跳跃（UDP Hop）
              </div>
              <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                客户端在指定 UDP 端口段动态切换发包；节点防火墙开启「自动关联组」时将自动放行并把跳跃端口段 NAT 重定向至本入站监听端口
              </div>
            </div>
            <Switch
              checked={hysteriaDraft.udpHopEnabled}
              onCheckedChange={(checked) => patchHy({ udpHopEnabled: checked })}
              aria-label="启用 Hysteria2 端口跳跃"
            />
          </div>

          {hysteriaDraft.udpHopEnabled ? (
            <div className="grid grid-cols-1 gap-3 pt-1 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  跳跃端口段 Hop Ports *
                </span>
                <Input
                  aria-label="Hysteria2 跳跃端口段"
                  value={hysteriaDraft.udpHopPorts}
                  onChange={(e) => patchHy({ udpHopPorts: e.target.value })}
                  placeholder="20000-50000"
                  className="font-mono text-xs"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  跳跃间隔 Hop Interval (秒)
                </span>
                <Input
                  aria-label="Hysteria2 跳跃间隔"
                  value={hysteriaDraft.udpHopInterval}
                  onChange={(e) => patchHy({ udpHopInterval: e.target.value })}
                  placeholder="5-10"
                  className="font-mono text-xs"
                />
              </label>
            </div>
          ) : null}
        </div>

        <div className="xmb-inner space-y-3 p-3.5">
          <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
            QUIC 拥塞控制（Congestion）
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">拥塞控制算法</span>
              <NativeSelect
                aria-label="Hysteria2 拥塞控制算法"
                value={hysteriaDraft.congestion}
                onChange={(e) =>
                  patchHy({ congestion: e.target.value as HysteriaCongestionPick })
                }
              >
                <option value="bbr">BBR（推荐）</option>
                <option value="brutal">Brutal（自适应固定带宽）</option>
                <option value="force-brutal">Force Brutal（强制固定带宽）</option>
                <option value="reno">Reno（保守标准）</option>
                <option value="">不额外指定（底层默认）</option>
              </NativeSelect>
            </label>

            {hysteriaDraft.congestion === 'bbr' ? (
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">BBR 档位 Profile</span>
                <NativeSelect
                  aria-label="Hysteria2 BBR 档位"
                  value={hysteriaDraft.bbrProfile}
                  onChange={(e) => patchHy({ bbrProfile: e.target.value as BbrProfile })}
                >
                  <option value="standard">standard（标准均衡，默认）</option>
                  <option value="conservative">conservative（保守低丢包）</option>
                  <option value="aggressive">aggressive（激进高吞吐）</option>
                </NativeSelect>
              </label>
            ) : null}
          </div>

          {hysteriaDraft.congestion === 'brutal' ||
          hysteriaDraft.congestion === 'force-brutal' ? (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  Brutal 上行带宽 *
                </span>
                <Input
                  aria-label="Hysteria2 Brutal 上行带宽"
                  value={hysteriaDraft.brutalUp}
                  onChange={(e) => patchHy({ brutalUp: e.target.value })}
                  placeholder="100 mbps"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  Brutal 下行带宽 *
                </span>
                <Input
                  aria-label="Hysteria2 Brutal 下行带宽"
                  value={hysteriaDraft.brutalDown}
                  onChange={(e) => patchHy({ brutalDown: e.target.value })}
                  placeholder="100 mbps"
                />
              </label>
            </div>
          ) : null}
        </div>

        <div className="xmb-inner space-y-3 p-3.5">
          <div className="flex items-center justify-between gap-3">
            <div>
              <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
                Salamander UDP 混淆（可选）
              </div>
              <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                对 QUIC 首包与负载启用 Salamander 混淆（订阅链接自动附带 obfs=salamander）
              </div>
            </div>
            <Switch
              checked={hysteriaDraft.salamanderEnabled}
              onCheckedChange={(checked) => {
                patchHy({
                  salamanderEnabled: checked,
                  salamanderPassword:
                    checked && !hysteriaDraft.salamanderPassword.trim()
                      ? RandomUtil.randomSeq(24)
                      : hysteriaDraft.salamanderPassword,
                });
              }}
              aria-label="启用 Salamander UDP 混淆"
            />
          </div>

          {hysteriaDraft.salamanderEnabled ? (
            <div className="flex items-end gap-2">
              <label className="block flex-1 space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  Salamander 混淆密码 *
                </span>
                <Input
                  aria-label="Salamander 混淆密码"
                  value={hysteriaDraft.salamanderPassword}
                  onChange={(e) => patchHy({ salamanderPassword: e.target.value })}
                  placeholder="输入或随机生成混淆密码"
                  className="font-mono text-xs"
                />
              </label>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                className="h-9"
                onClick={() => patchHy({ salamanderPassword: RandomUtil.randomSeq(24) })}
              >
                <Sparkles className="h-3.5 w-3.5" />
                随机密码
              </Button>
            </div>
          ) : null}
        </div>
      </div>
    );
  }

  const uplinkMethods = xhttpUplinkMethods(xhttpDraft.mode);
  const canSeparateDownload = xhttpDraft.mode !== 'stream-one';

  return (
    <div className="space-y-4">
      <label className="block space-y-1">
        <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
          传输协议 Network
        </span>
        <NativeSelect value={network} onChange={(e) => onNetworkChange(e.target.value)}>
          {NETWORKS.map((n) => (
            <option key={n.value} value={n.value}>
              {n.label}
            </option>
          ))}
        </NativeSelect>
      </label>

      {network === 'ws' ? (
        <div className="xmb-inner grid grid-cols-1 gap-3 p-3.5 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">请求路径 Path</span>
            <Input
              value={wsPath}
              onChange={(e) => onWsPathChange(e.target.value)}
              placeholder="/ws"
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">Host 头（可选）</span>
            <Input
              value={wsHost}
              onChange={(e) => onWsHostChange(e.target.value)}
              placeholder="cdn.example.com"
            />
          </label>
        </div>
      ) : null}

      {network === 'grpc' ? (
        <div className="xmb-inner p-3.5">
          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">gRPC ServiceName</span>
            <Input
              value={grpcServiceName}
              onChange={(e) => onGrpcServiceNameChange(e.target.value)}
              placeholder="grpc"
            />
          </label>
        </div>
      ) : null}

      {network === 'httpupgrade' ? (
        <div className="space-y-3">
          <div className="xmb-inner space-y-3 p-3.5">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">请求路径 Path</span>
                <Input
                  aria-label="HTTPUpgrade Path"
                  value={httpUpgradeDraft.path}
                  onChange={(e) => patchHu({ path: e.target.value })}
                  placeholder="/upgrade"
                />
              </label>
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  Host 头（可选）
                </span>
                <Input
                  aria-label="HTTPUpgrade Host"
                  value={httpUpgradeDraft.host}
                  onChange={(e) => patchHu({ host: e.target.value })}
                  placeholder="cdn.example.com"
                />
              </label>
            </div>

            <div className="flex items-center justify-between rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] px-3 py-2">
              <div>
                <div className="text-xs font-medium text-[color:var(--xmb-text)]">
                  接收 PROXY Protocol（acceptProxyProtocol）
                </div>
                <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  由前置 Nginx / HAProxy / Fallbacks 以 PROXY Protocol 转发真实客户端 IP 时开启
                </div>
              </div>
              <Switch
                checked={httpUpgradeDraft.acceptProxyProtocol}
                onCheckedChange={(checked) => patchHu({ acceptProxyProtocol: checked })}
                aria-label="启用 HTTPUpgrade Accept Proxy Protocol"
              />
            </div>

            <HeaderRowsEditor
              label="自定义 HTTP 请求头（Headers）"
              rows={httpUpgradeDraft.headers}
              onChange={(rows) => patchHu({ headers: rows })}
            />
          </div>
        </div>
      ) : null}

      {network === 'xhttp' ? (
        <div className="space-y-3">
          <div className="xmb-inner grid grid-cols-1 gap-3 p-3.5 sm:grid-cols-3">
            <label className="block space-y-1">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">XHTTP Path</span>
              <Input
                aria-label="XHTTP Path"
                value={xhttpDraft.path}
                onChange={(e) => patchXhttp({ path: e.target.value })}
                placeholder="/xhttp"
              />
            </label>
            <label className="block space-y-1">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">
                XHTTP Host（可选）
              </span>
              <Input
                aria-label="XHTTP Host"
                value={xhttpDraft.host}
                onChange={(e) => patchXhttp({ host: e.target.value })}
                placeholder="example.com"
              />
            </label>
            <label className="block space-y-1">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">传输模式 Mode</span>
              <NativeSelect
                aria-label="XHTTP 传输模式"
                value={xhttpDraft.mode}
                onChange={(e) => {
                  const nextMode = e.target.value as XHttpMode;
                  const nextMethod =
                    nextMode !== 'packet-up' &&
                    (xhttpDraft.uplinkHTTPMethod === 'GET' ||
                      xhttpDraft.uplinkHTTPMethod === 'HEAD')
                      ? ''
                      : xhttpDraft.uplinkHTTPMethod;
                  onXhttpDraftChange({
                    ...xhttpDraft,
                    mode: nextMode,
                    uplinkHTTPMethod: nextMethod,
                    download:
                      nextMode === 'stream-one'
                        ? { ...xhttpDraft.download, enabled: false }
                        : xhttpDraft.download,
                  });
                }}
              >
                {XHTTP_MODES.map((m) => (
                  <option key={m.value} value={m.value}>
                    {m.label}
                  </option>
                ))}
              </NativeSelect>
            </label>
          </div>

          <div className="xmb-inner space-y-3 p-3.5">
            <div className="flex items-center justify-between gap-3">
              <div>
                <div className="flex items-center gap-2">
                  <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
                    上下行分离（独立下载通道 downloadSettings）
                  </span>
                  <Badge tone={xhttpDraft.download.enabled ? 'green' : 'neutral'}>
                    {xhttpDraft.download.enabled ? '已开启' : '未启用'}
                  </Badge>
                </div>
                <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  {canSeparateDownload
                    ? '例如上行走 CDN（packet-up / stream-up），下行直连高带宽 REALITY / TLS 通道；订阅 extra 将自动序列化该配置'
                    : '当前传输模式为 stream-one（单连接双向流），与独立下载通道互斥，切换为 auto / packet-up / stream-up 后可开启'}
                </div>
              </div>
              <Switch
                disabled={!canSeparateDownload}
                checked={canSeparateDownload && xhttpDraft.download.enabled}
                onCheckedChange={(checked) =>
                  patchXhttpDownload({
                    enabled: checked,
                    path: xhttpDraft.download.path || xhttpDraft.path,
                  })
                }
                aria-label="启用 XHTTP 独立下载通道"
              />
            </div>

            {canSeparateDownload && xhttpDraft.download.enabled ? (
              <div className="space-y-3 rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                    快捷填充下行直连参数（填入后各项仍可自由修改）
                  </span>
                  {onFillCurrentInboundDownload ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      onClick={onFillCurrentInboundDownload}
                    >
                      <Sparkles className="h-3.5 w-3.5" />
                      一键带入本入站直连参数
                    </Button>
                  ) : null}
                </div>
                {siblingXhttpInbounds.length > 0 ? (
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                      从本节点已有 XHTTP 入站快捷带入参数（可选）
                    </span>
                    <NativeSelect
                      aria-label="从已有 XHTTP 入站带入下载通道参数"
                      defaultValue=""
                      onChange={(e) => {
                        const pickedId = Number(e.target.value);
                        if (!pickedId) return;
                        const target = siblingXhttpInbounds.find((ib) => ib.id === pickedId);
                        if (!target) return;
                        patchXhttpDownload(
                          deriveXhttpDownloadFromInbound(
                            target.streamSettings,
                            target.port,
                            nodeAddressHint,
                          ),
                        );
                        e.target.value = '';
                      }}
                      className="h-8 text-xs"
                    >
                      <option value="">选择已有 XHTTP 入站一键填入…</option>
                      {siblingXhttpInbounds.map((ib) => (
                        <option key={ib.id} value={ib.id}>
                          {ib.remark || ib.tag || `#${ib.id}`} · :{ib.port}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                ) : null}

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <label className="block space-y-1 sm:col-span-2">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载连接地址 Address（域名或 IP）*
                    </span>
                    <Input
                      aria-label="XHTTP 下载通道地址"
                      value={xhttpDraft.download.address}
                      onChange={(e) => patchXhttpDownload({ address: e.target.value })}
                      placeholder="direct.example.com 或节点公网 IP"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载端口 Port *
                    </span>
                    <Input
                      type="number"
                      min={1}
                      max={65535}
                      aria-label="XHTTP 下载通道端口"
                      value={xhttpDraft.download.port}
                      onChange={(e) => patchXhttpDownload({ port: e.target.value })}
                      className="tabular-nums"
                    />
                  </label>
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载请求路径 Path
                    </span>
                    <Input
                      aria-label="XHTTP 下载通道 Path"
                      value={xhttpDraft.download.path}
                      onChange={(e) => patchXhttpDownload({ path: e.target.value })}
                      placeholder={xhttpDraft.path || '/xhttp'}
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载 Host 头（可选）
                    </span>
                    <Input
                      aria-label="XHTTP 下载通道 Host"
                      value={xhttpDraft.download.host}
                      onChange={(e) => patchXhttpDownload({ host: e.target.value })}
                      placeholder="dl.example.com"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载 Padding（可选）
                    </span>
                    <Input
                      aria-label="XHTTP 下载通道 Padding"
                      value={xhttpDraft.download.xPaddingBytes}
                      onChange={(e) => patchXhttpDownload({ xPaddingBytes: e.target.value })}
                      placeholder={xhttpDraft.xPaddingBytes || '100-1000'}
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      下载安全模式 Security
                    </span>
                    <NativeSelect
                      aria-label="XHTTP 下载通道安全模式"
                      value={xhttpDraft.download.security}
                      onChange={(e) =>
                        patchXhttpDownload({
                          security: e.target.value as XhttpDownloadSecurity,
                        })
                      }
                    >
                      <option value="reality">REALITY</option>
                      <option value="tls">TLS</option>
                      <option value="none">无加密 (none)</option>
                    </NativeSelect>
                  </label>
                </div>

                {xhttpDraft.download.security === 'tls' ? (
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                    <label className="block space-y-1">
                      <span className="text-xs text-[color:var(--xmb-text-muted)]">
                        下载 TLS SNI
                      </span>
                      <Input
                        aria-label="XHTTP 下载通道 TLS SNI"
                        value={xhttpDraft.download.tlsServerName}
                        onChange={(e) => patchXhttpDownload({ tlsServerName: e.target.value })}
                        placeholder="dl.example.com"
                      />
                    </label>
                    <label className="block space-y-1">
                      <span className="text-xs text-[color:var(--xmb-text-muted)]">
                        uTLS 浏览器指纹
                      </span>
                      <NativeSelect
                        aria-label="XHTTP 下载通道 TLS 指纹"
                        value={xhttpDraft.download.tlsFingerprint}
                        onChange={(e) =>
                          patchXhttpDownload({
                            tlsFingerprint: e.target.value as TlsFingerprint,
                          })
                        }
                      >
                        {TLS_FINGERPRINT_OPTIONS.map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </NativeSelect>
                    </label>
                    <label className="block space-y-1">
                      <span className="text-xs text-[color:var(--xmb-text-muted)]">
                        ALPN（逗号分隔）
                      </span>
                      <Input
                        aria-label="XHTTP 下载通道 TLS ALPN"
                        value={xhttpDraft.download.tlsAlpn}
                        onChange={(e) => patchXhttpDownload({ tlsAlpn: e.target.value })}
                        placeholder="h2,http/1.1"
                      />
                    </label>
                  </div>
                ) : null}

                {xhttpDraft.download.security === 'reality' ? (
                  <div className="space-y-3">
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">
                          下载端 REALITY 公钥 PublicKey *
                        </span>
                        <Input
                          aria-label="XHTTP 下载通道 REALITY 公钥"
                          value={xhttpDraft.download.realityPublicKey}
                          onChange={(e) =>
                            patchXhttpDownload({ realityPublicKey: e.target.value })
                          }
                          placeholder="43 字符 Base64URL 公钥"
                          className="font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">
                          下载端 REALITY SNI
                        </span>
                        <Input
                          aria-label="XHTTP 下载通道 REALITY SNI"
                          value={xhttpDraft.download.realityServerName}
                          onChange={(e) =>
                            patchXhttpDownload({ realityServerName: e.target.value })
                          }
                          placeholder="www.example.com"
                        />
                      </label>
                    </div>
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">
                          ShortId（偶数位 hex）
                        </span>
                        <Input
                          aria-label="XHTTP 下载通道 REALITY ShortId"
                          value={xhttpDraft.download.realityShortId}
                          onChange={(e) =>
                            patchXhttpDownload({ realityShortId: e.target.value })
                          }
                          placeholder="abcd"
                          className="font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">
                          uTLS 浏览器指纹
                        </span>
                        <NativeSelect
                          aria-label="XHTTP 下载通道 REALITY 指纹"
                          value={xhttpDraft.download.realityFingerprint}
                          onChange={(e) =>
                            patchXhttpDownload({
                              realityFingerprint: e.target.value as UtlsFingerprint,
                            })
                          }
                        >
                          {REALITY_FINGERPRINT_OPTIONS.map((opt) => (
                            <option key={opt.value} value={opt.value}>
                              {opt.label}
                            </option>
                          ))}
                        </NativeSelect>
                      </label>
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">SpiderX</span>
                        <Input
                          aria-label="XHTTP 下载通道 SpiderX"
                          value={xhttpDraft.download.realitySpiderX}
                          onChange={(e) =>
                            patchXhttpDownload({ realitySpiderX: e.target.value })
                          }
                          placeholder="/"
                        />
                      </label>
                    </div>
                  </div>
                ) : null}
              </div>
            ) : null}
          </div>

          <div className="xmb-inner p-3.5 space-y-3">
            <button
              type="button"
              onClick={() => patchXhttp({ advancedOpen: !xhttpDraft.advancedOpen })}
              className="flex w-full items-center justify-between text-left text-xs font-semibold text-[color:var(--xmb-text)] cursor-pointer"
            >
              <span>高级传输选项（Padding / Session / XMUX / 请求头）</span>
              <ChevronDown
                className={`h-4 w-4 text-[color:var(--xmb-text-muted)] transition-transform ${
                  xhttpDraft.advancedOpen ? 'rotate-180' : ''
                }`}
              />
            </button>

            {xhttpDraft.advancedOpen ? (
              <div className="space-y-3 pt-1">
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      Padding 字节范围（xPaddingBytes）
                    </span>
                    <Input
                      aria-label="XHTTP Padding 字节范围"
                      value={xhttpDraft.xPaddingBytes}
                      onChange={(e) => patchXhttp({ xPaddingBytes: e.target.value })}
                      placeholder="100-1000"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      上行 HTTP 方法（uplinkHTTPMethod）
                    </span>
                    <NativeSelect
                      aria-label="XHTTP 上行 HTTP 方法"
                      value={xhttpDraft.uplinkHTTPMethod}
                      onChange={(e) => patchXhttp({ uplinkHTTPMethod: e.target.value })}
                    >
                      {uplinkMethods.map((m) => (
                        <option key={m.value} value={m.value} disabled={m.disabled}>
                          {m.label}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                </div>

                <div className="rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2.5 space-y-2.5">
                  <div className="flex items-center justify-between">
                    <div>
                      <div className="text-xs font-medium text-[color:var(--xmb-text)]">
                        Padding 混淆模式（xPaddingObfsMode）
                      </div>
                      <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        自定义随机填充数据的携带位置与键名（开启上下行分离时会自动同步到下载端）
                      </div>
                    </div>
                    <Switch
                      checked={xhttpDraft.xPaddingObfsMode}
                      onCheckedChange={(checked) => patchXhttp({ xPaddingObfsMode: checked })}
                      aria-label="启用 XHTTP Padding 混淆模式"
                    />
                  </div>
                  {xhttpDraft.xPaddingObfsMode ? (
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          Placement
                        </span>
                        <NativeSelect
                          value={xhttpDraft.xPaddingPlacement}
                          onChange={(e) => patchXhttp({ xPaddingPlacement: e.target.value })}
                          className="h-8 text-xs"
                        >
                          {PLACEMENT_OPTIONS.map((o) => (
                            <option key={o.value} value={o.value}>
                              {o.label}
                            </option>
                          ))}
                        </NativeSelect>
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          Header 名
                        </span>
                        <Input
                          value={xhttpDraft.xPaddingHeader}
                          onChange={(e) => patchXhttp({ xPaddingHeader: e.target.value })}
                          placeholder="X-Pad"
                          className="h-8 text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          Key 名
                        </span>
                        <Input
                          value={xhttpDraft.xPaddingKey}
                          onChange={(e) => patchXhttp({ xPaddingKey: e.target.value })}
                          placeholder="pad"
                          className="h-8 text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          Method
                        </span>
                        <NativeSelect
                          value={xhttpDraft.xPaddingMethod}
                          onChange={(e) => patchXhttp({ xPaddingMethod: e.target.value })}
                          className="h-8 text-xs"
                        >
                          <option value="">默认 (repeat-x)</option>
                          <option value="repeat-x">repeat-x</option>
                          <option value="tokenish">tokenish</option>
                        </NativeSelect>
                      </label>
                    </div>
                  ) : null}
                </div>

                <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      Session 位置
                    </span>
                    <NativeSelect
                      value={xhttpDraft.sessionIDPlacement}
                      onChange={(e) => patchXhttp({ sessionIDPlacement: e.target.value })}
                    >
                      {PLACEMENT_OPTIONS.map((o) => (
                        <option key={o.value} value={o.value}>
                          {o.label}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">Session Key</span>
                    <Input
                      value={xhttpDraft.sessionIDKey}
                      onChange={(e) => patchXhttp({ sessionIDKey: e.target.value })}
                      placeholder="默认留空"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">Seq 位置</span>
                    <NativeSelect
                      value={xhttpDraft.seqPlacement}
                      onChange={(e) => patchXhttp({ seqPlacement: e.target.value })}
                    >
                      {PLACEMENT_OPTIONS.map((o) => (
                        <option key={o.value} value={o.value}>
                          {o.label}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">Seq Key</span>
                    <Input
                      value={xhttpDraft.seqKey}
                      onChange={(e) => patchXhttp({ seqKey: e.target.value })}
                      placeholder="默认留空"
                    />
                  </label>
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <div className="flex items-center justify-between rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] px-3 py-2">
                    <span className="text-xs text-[color:var(--xmb-text)]">
                      隐藏 gRPC 头（noGRPCHeader）
                    </span>
                    <Switch
                      checked={xhttpDraft.noGRPCHeader}
                      onCheckedChange={(checked) => patchXhttp({ noGRPCHeader: checked })}
                      aria-label="隐藏 gRPC 头"
                    />
                  </div>
                  <div className="flex items-center justify-between rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] px-3 py-2">
                    <span className="text-xs text-[color:var(--xmb-text)]">
                      禁用服务端 SSE 头（noSSEHeader）
                    </span>
                    <Switch
                      checked={xhttpDraft.noSSEHeader}
                      onCheckedChange={(checked) => patchXhttp({ noSSEHeader: checked })}
                      aria-label="禁用服务端 SSE 头"
                    />
                  </div>
                </div>

                <div className="rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2.5 space-y-2.5">
                  <div className="flex items-center justify-between">
                    <div>
                      <div className="text-xs font-medium text-[color:var(--xmb-text)]">
                        XMUX 连接多路复用（下发至客户端订阅 extra）
                      </div>
                      <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                        控制客户端连接池大小与单连接请求复用上限（maxConnections 与 maxConcurrency 二选一）
                      </div>
                    </div>
                    <Switch
                      checked={xhttpDraft.enableXmux}
                      onCheckedChange={(checked) => patchXhttp({ enableXmux: checked })}
                      aria-label="启用 XHTTP XMUX"
                    />
                  </div>
                  {xhttpDraft.enableXmux ? (
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-5">
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          maxConnections
                        </span>
                        <Input
                          value={xhttpDraft.xmuxMaxConnections}
                          onChange={(e) => patchXhttp({ xmuxMaxConnections: e.target.value })}
                          placeholder="3"
                          className="h-8 font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          maxConcurrency
                        </span>
                        <Input
                          value={xhttpDraft.xmuxMaxConcurrency}
                          onChange={(e) => patchXhttp({ xmuxMaxConcurrency: e.target.value })}
                          placeholder="留空"
                          className="h-8 font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          cMaxReuseTimes
                        </span>
                        <Input
                          value={xhttpDraft.xmuxCMaxReuseTimes}
                          onChange={(e) => patchXhttp({ xmuxCMaxReuseTimes: e.target.value })}
                          placeholder="0"
                          className="h-8 font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          hMaxRequestTimes
                        </span>
                        <Input
                          value={xhttpDraft.xmuxHMaxRequestTimes}
                          onChange={(e) => patchXhttp({ xmuxHMaxRequestTimes: e.target.value })}
                          placeholder="600-900"
                          className="h-8 font-mono text-xs"
                        />
                      </label>
                      <label className="block space-y-0.5">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          hMaxReusableSecs
                        </span>
                        <Input
                          value={xhttpDraft.xmuxHMaxReusableSecs}
                          onChange={(e) => patchXhttp({ xmuxHMaxReusableSecs: e.target.value })}
                          placeholder="1800-3000"
                          className="h-8 font-mono text-xs"
                        />
                      </label>
                    </div>
                  ) : null}
                </div>

                <HeaderRowsEditor
                  label="自定义 HTTP 请求头（Headers）"
                  rows={xhttpDraft.headers}
                  onChange={(rows) => patchXhttp({ headers: rows })}
                />
              </div>
            ) : null}
          </div>
        </div>
      ) : null}
    </div>
  );
}
