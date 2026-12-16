import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import type { FallbackDraftRow, SiblingInboundOption } from './inboundDrawerForm';

export interface InboundFallbacksSectionProps {
  fallbacks: FallbackDraftRow[];
  canHostFallbacks: boolean;
  hasVlessDecryption: boolean;
  eligibleChildInbounds: SiblingInboundOption[];
  onAddFallback: () => void;
  onAddAllFallbacks: () => void;
  onUpdateFallback: (rowKey: string, patch: Partial<FallbackDraftRow>) => void;
  onMoveFallback: (idx: number, delta: -1 | 1) => void;
  onRemoveFallback: (rowKey: string) => void;
}

export function InboundFallbacksSection({
  fallbacks,
  canHostFallbacks,
  hasVlessDecryption,
  eligibleChildInbounds,
  onAddFallback,
  onAddAllFallbacks,
  onUpdateFallback,
  onMoveFallback,
  onRemoveFallback,
}: InboundFallbacksSectionProps) {
  return (
    <div className="xmb-inner space-y-3 p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
            Fallbacks 回落设置
          </span>
          <Badge tone={fallbacks.length > 0 ? 'primary' : 'neutral'}>{fallbacks.length} 条</Badge>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            size="sm"
            variant="secondary"
            disabled={!canHostFallbacks}
            onClick={onAddFallback}
          >
            <Plus className="h-3.5 w-3.5" />
            添加回落
          </Button>
          {eligibleChildInbounds.length > 0 ? (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              disabled={!canHostFallbacks}
              onClick={onAddAllFallbacks}
            >
              一键添加本节点入站
            </Button>
          ) : null}
        </div>
      </div>

      {!canHostFallbacks ? (
        <p className="text-[11px] text-[color:var(--xmb-warn)]">
          {hasVlessDecryption
            ? '已启用 VLESS ENC 服务端解密：Xray 不允许同时启用 Fallbacks 回落（如需回落请先清空 ENC 密钥）。'
            : 'Fallbacks 回落仅在传输协议为 TCP 且安全模式为 TLS 或 REALITY 时生效。'}
        </p>
      ) : fallbacks.length === 0 ? (
        <p className="text-[11px] text-[color:var(--xmb-text-muted)]">
          尚未配置回落规则。可按 SNI / ALPN / Path 将非代理探测流量分流至本节点其他入站或本地 Web 服务端口。
        </p>
      ) : null}

      {fallbacks.length > 0 ? (
        <div className="space-y-2.5">
          {fallbacks.map((fb, idx) => (
            <div
              key={fb.rowKey}
              className="rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2.5 space-y-2"
            >
              <div className="flex items-center gap-1.5">
                <NativeSelect
                  aria-label={`回落规则 ${idx + 1} 关联入站`}
                  value={fb.childId ? String(fb.childId) : '0'}
                  onChange={(e) => {
                    const picked = Number(e.target.value);
                    onUpdateFallback(fb.rowKey, {
                      childId: picked > 0 ? picked : null,
                    });
                  }}
                  className="h-8 flex-1 text-xs"
                >
                  <option value="0">手动指定目标地址 / 端口（不关联入站）</option>
                  {eligibleChildInbounds.map((ib) => (
                    <option key={ib.id} value={ib.id}>
                      {ib.remark || ib.tag || `#${ib.id}`} · {(ib.protocol || '').toUpperCase()}:
                      {ib.port}
                    </option>
                  ))}
                </NativeSelect>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-7 w-7"
                  disabled={idx === 0}
                  aria-label={`上移回落规则 ${idx + 1}`}
                  onClick={() => onMoveFallback(idx, -1)}
                >
                  <ArrowUp className="h-3.5 w-3.5" />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-7 w-7"
                  disabled={idx === fallbacks.length - 1}
                  aria-label={`下移回落规则 ${idx + 1}`}
                  onClick={() => onMoveFallback(idx, 1)}
                >
                  <ArrowDown className="h-3.5 w-3.5" />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-7 w-7"
                  aria-label={`删除回落规则 ${idx + 1}`}
                  onClick={() => onRemoveFallback(fb.rowKey)}
                >
                  <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                </Button>
              </div>

              <div className="grid grid-cols-2 gap-2 sm:grid-cols-5">
                <label className="block space-y-0.5">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">SNI</span>
                  <Input
                    aria-label={`回落规则 ${idx + 1} SNI`}
                    value={fb.name}
                    onChange={(e) => onUpdateFallback(fb.rowKey, { name: e.target.value })}
                    placeholder="任意"
                    className="h-7 text-xs"
                  />
                </label>
                <label className="block space-y-0.5">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">ALPN</span>
                  <Input
                    aria-label={`回落规则 ${idx + 1} ALPN`}
                    value={fb.alpn}
                    onChange={(e) => onUpdateFallback(fb.rowKey, { alpn: e.target.value })}
                    placeholder="h2 / http/1.1"
                    className="h-7 text-xs"
                  />
                </label>
                <label className="block space-y-0.5">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">Path</span>
                  <Input
                    aria-label={`回落规则 ${idx + 1} Path`}
                    value={fb.path}
                    onChange={(e) => onUpdateFallback(fb.rowKey, { path: e.target.value })}
                    placeholder="/ws"
                    className="h-7 text-xs"
                  />
                </label>
                <label className="block space-y-0.5">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">目标 Dest</span>
                  <Input
                    aria-label={`回落规则 ${idx + 1} Dest`}
                    value={fb.dest}
                    onChange={(e) => onUpdateFallback(fb.rowKey, { dest: e.target.value })}
                    placeholder={fb.childId ? '自动推导' : '8080 或 127.0.0.1:80'}
                    className="h-7 font-mono text-xs"
                  />
                </label>
                <label className="block space-y-0.5">
                  <span className="text-[11px] text-[color:var(--xmb-text-muted)]">xver</span>
                  <NativeSelect
                    aria-label={`回落规则 ${idx + 1} xver`}
                    value={String(fb.xver)}
                    onChange={(e) =>
                      onUpdateFallback(fb.rowKey, { xver: Number(e.target.value) || 0 })
                    }
                    className="h-7 text-xs"
                  >
                    <option value="0">0 (关闭)</option>
                    <option value="1">1 (PROXY v1)</option>
                    <option value="2">2 (PROXY v2)</option>
                  </NativeSelect>
                </label>
              </div>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );
}
