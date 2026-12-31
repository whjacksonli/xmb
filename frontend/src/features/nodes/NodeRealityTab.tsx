import { useState } from 'react';
import { CheckCircle2, Plus, Radar, Sparkles, Star, XCircle } from 'lucide-react';
import type { Node, RealityScanResult } from '@/generated/zod';
import { DEFAULT_REALITY_TARGET } from '@/lib/xray/stream-defaults';
import { HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { Input, Textarea } from '@/components/ui/input';
import { GlassCard, InnerTile } from '@/components/xmb/GlassCard';
import { mergeRealityTargetServerNames } from './inboundDrawerForm';

const PRESET_GLOBAL = [
  DEFAULT_REALITY_TARGET,
  'www.amazon.com:443',
  'aws.amazon.com:443',
  'www.samsung.com:443',
  'www.nvidia.com:443',
  'www.amd.com:443',
  'www.intel.com:443',
  'www.sony.com:443',
  'dl.google.com:443',
].join('\n');

const PRESET_ENTERPRISE = [
  'www.apple.com:443',
  'itunes.apple.com:443',
  'learn.microsoft.com:443',
  'www.cisco.com:443',
  'www.oracle.com:443',
  'developer.nvidia.com:443',
].join('\n');

export interface RealityPresetSelection {
  target: string;
  serverNames: string[];
}

export interface NodeRealityTabProps {
  node: Node;
  onUseTargetForInbound: (preset: RealityPresetSelection) => void;
}

function renderStars(item: RealityScanResult): { label: string; count: number; tone: 'green' | 'amber' | 'red' } {
  if (!item.feasible) {
    return { label: '不可用', count: 0, tone: 'red' };
  }
  if (item.latencyMs > 0 && item.latencyMs <= 60) {
    return { label: '极佳同城', count: 3, tone: 'green' };
  }
  if (item.latencyMs > 0 && item.latencyMs <= 160) {
    return { label: '推荐可用', count: 2, tone: 'green' };
  }
  return { label: '跨区偏慢', count: 1, tone: 'amber' };
}

function latencyColorClass(ms: number): string {
  if (ms <= 0) return 'text-[color:var(--xmb-text-muted)]';
  if (ms <= 80) return 'text-[color:var(--xmb-success)]';
  if (ms <= 180) return 'text-[color:var(--xmb-warning)]';
  return 'text-[color:var(--xmb-danger)]';
}

export function NodeRealityTab({ node, onUseTargetForInbound }: NodeRealityTabProps) {
  const isLocal = node.mode === 'local';
  const [targetsText, setTargetsText] = useState(PRESET_GLOBAL);
  const [defaultPort, setDefaultPort] = useState('443');
  const [scanning, setScanning] = useState(false);
  const [results, setResults] = useState<RealityScanResult[]>([]);

  const handleScan = async () => {
    setScanning(true);
    try {
      const msg = await HttpUtil.post<RealityScanResult[]>(
        `/panel/api/nodes/scanReality/${node.id}`,
        {
          targets: targetsText,
          port: Number(defaultPort) || 443,
          timeoutMs: 8000,
        },
        { silent: true },
      );
      if (msg.success && Array.isArray(msg.obj)) {
        setResults(msg.obj);
        const feasibleCount = msg.obj.filter((r) => r.feasible).length;
        getMessage().success(
          `从「${node.name}」扫描完成：${feasibleCount}/${msg.obj.length} 个目标满足 REALITY 条件`,
        );
      } else {
        getMessage().error(msg.msg || 'REALITY 探测失败，请确认节点在线');
      }
    } finally {
      setScanning(false);
    }
  };

  return (
    <div className="space-y-4">
      <GlassCard className="space-y-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div className="flex items-center gap-2">
              <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
                节点本机视角 REALITY 伪装目标探测
              </h3>
              <Badge tone="primary">
                探测源：{node.name} ({isLocal ? '主控本机' : node.remoteIp || node.address || 'Agent'})
              </Badge>
            </div>
            <p className="mt-0.5 text-xs text-[color:var(--xmb-text-muted)]">
              由当前节点直接对外发起 TLS 1.3 + X25519 + HTTP/2 握手，测量真实就近握手延迟并提取可用 SAN 域名。
            </p>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => setTargetsText(PRESET_GLOBAL)}
            >
              <Sparkles className="h-3.5 w-3.5" />
              常用 CDN / 科技站预设
            </Button>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => setTargetsText(PRESET_ENTERPRISE)}
            >
              Apple / 企业站预设
            </Button>
          </div>
        </div>

        <div className="grid grid-cols-1 gap-3 md:grid-cols-12">
          <label className="block space-y-1 md:col-span-9">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              候选域名或 CIDR（每行或逗号分隔，留空使用内置默认候选集）
            </span>
            <Textarea
              value={targetsText}
              onChange={(e) => setTargetsText(e.target.value)}
              placeholder={DEFAULT_REALITY_TARGET}
              className="min-h-[110px] font-mono text-xs"
            />
          </label>

          <div className="flex flex-col justify-between gap-3 md:col-span-3">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                默认探测端口
              </span>
              <Input
                type="number"
                min={1}
                max={65535}
                value={defaultPort}
                onChange={(e) => setDefaultPort(e.target.value)}
                className="tabular-nums"
              />
            </label>

            <Button disabled={scanning} onClick={handleScan} className="w-full">
              <Radar className={`h-4 w-4 ${scanning ? 'animate-spin' : ''}`} />
              {scanning ? '正在从本节点扫描…' : '从本节点开始扫描'}
            </Button>
          </div>
        </div>
      </GlassCard>

      {results.length > 0 ? (
        <GlassCard className="space-y-3 p-4">
          <div className="flex items-center justify-between">
            <h4 className="text-sm font-semibold text-[color:var(--xmb-text)]">
              扫描结果 ({results.filter((r) => r.feasible).length} 可用 / 共 {results.length} 项)
            </h4>
            <span className="text-xs text-[color:var(--xmb-text-muted)]">
              已按可用性与当前节点握手延迟升序排列
            </span>
          </div>

          <div className="space-y-2">
            {results.map((item) => {
              const rating = renderStars(item);
              const rawSans = Array.isArray(item.serverNames) && item.serverNames.length > 0
                ? item.serverNames
                : item.host
                  ? [item.host]
                  : [];
              const sans = mergeRealityTargetServerNames(item.target, rawSans);

              return (
                <InnerTile
                  key={item.target}
                  className="flex flex-wrap items-center justify-between gap-3 p-3"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      {item.feasible ? (
                        <CheckCircle2 className="h-4 w-4 shrink-0 text-[color:var(--xmb-success)]" />
                      ) : (
                        <XCircle className="h-4 w-4 shrink-0 text-[color:var(--xmb-danger)]" />
                      )}
                      <span className="font-mono text-sm font-semibold text-[color:var(--xmb-text)]">
                        {item.target}
                      </span>
                      {item.ip ? (
                        <span className="font-mono text-xs text-[color:var(--xmb-text-muted)]">
                          ({item.ip})
                        </span>
                      ) : null}
                      <span
                        className={`font-mono text-xs font-semibold tabular-nums ${latencyColorClass(
                          item.latencyMs,
                        )}`}
                      >
                        {item.latencyMs > 0 ? `${item.latencyMs} ms` : '—'}
                      </span>
                      <Badge tone={rating.tone}>
                        <span className="inline-flex items-center gap-0.5">
                          {rating.count > 0
                            ? Array.from({ length: rating.count }).map((_, i) => (
                                <Star key={i} className="h-3 w-3 fill-current" />
                              ))
                            : null}
                          {rating.label}
                        </span>
                      </Badge>
                    </div>

                    <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                      <Badge tone={item.tls13 ? 'green' : 'neutral'}>
                        TLS {item.tlsVersion || '—'}
                      </Badge>
                      <Badge tone={item.h2 ? 'green' : 'neutral'}>
                        ALPN {item.alpn || '—'}
                      </Badge>
                      <Badge tone={item.x25519 ? 'green' : 'neutral'}>
                        {item.curveID || '无 X25519'}
                      </Badge>
                      {sans.length > 0 ? (
                        <span className="truncate font-mono text-[color:var(--xmb-text-muted)]">
                          SAN: {sans.slice(0, 4).join(', ')}
                          {sans.length > 4 ? ` +${sans.length - 4}` : ''}
                        </span>
                      ) : null}
                      {!item.feasible && item.reason ? (
                        <span className="text-[color:var(--xmb-danger)]">{item.reason}</span>
                      ) : null}
                    </div>
                  </div>

                  {item.feasible ? (
                    <Button
                      size="sm"
                      onClick={() =>
                        onUseTargetForInbound({
                          target: item.target,
                          serverNames: sans.slice(0, 4),
                        })
                      }
                    >
                      <Plus className="h-3.5 w-3.5" />
                      一键以此新建入站
                    </Button>
                  ) : null}
                </InnerTile>
              );
            })}
          </div>
        </GlassCard>
      ) : null}
    </div>
  );
}
