import { useCallback, useEffect, useMemo, useState } from 'react';
import QRCode from 'qrcode';
import { ArrowDown, ArrowUp, Copy, GripVertical, RotateCcw, Save } from 'lucide-react';
import { z } from 'zod';
import { Modal } from '@/components/ui/dialog';
import { Button } from '@/components/ui/button';
import { Badge, type BadgeTone } from '@/components/ui/badge';
import { SubPreviewItemSchema, type SubPreviewItem } from '@/generated/zod';
import { buildClientSubUrl, loadClientShareLinks } from '@/lib/clients/share-links';
import { linkMetaText, parseLinkParts } from '@/lib/xray/link-label';
import type { ClientRecord, InboundOption } from '@/schemas/client';
import { ClipboardManager, HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { parseMsg } from '@/utils/zodValidate';

const JSON_HEADERS = { headers: { 'Content-Type': 'application/json' } } as const;
const SubPreviewListSchema = z.array(SubPreviewItemSchema);

export interface UserShareModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  client: ClientRecord | null;
  inboundsById: Record<number, InboundOption>;
  subPath: string;
  webDomain: string;
  subNoPort?: boolean;
  subURI?: string;
  publicBaseURL?: string;
}

function kindBadgeMeta(kind: string): { label: string; tone: BadgeTone } {
  switch (kind) {
    case 'forward':
      return { label: '转发链路', tone: 'amber' };
    case 'external_forward':
      return { label: '外部目标链路', tone: 'purple' };
    case 'client_link':
      return { label: '自定义链接', tone: 'green' };
    default:
      return { label: '直连入站', tone: 'primary' };
  }
}

export function UserShareModal({
  open,
  onOpenChange,
  client,
  inboundsById,
  subPath,
  webDomain,
  subNoPort = false,
  subURI = '',
  publicBaseURL = '',
}: UserShareModalProps) {
  const [svg, setSvg] = useState('');
  const [items, setItems] = useState<SubPreviewItem[]>([]);
  const [baselineKeys, setBaselineKeys] = useState<string[]>([]);
  const [loadingLinks, setLoadingLinks] = useState(false);
  const [savingOrder, setSavingOrder] = useState(false);
  const [applyGlobal, setApplyGlobal] = useState(true);
  const [draggingKey, setDraggingKey] = useState<string | null>(null);

  const subUrl = client
    ? buildClientSubUrl(client.subId, { subPath, webDomain, subNoPort, subURI, publicBaseURL })
    : '';

  const loadPreview = useCallback(async () => {
    if (!client) return;
    setLoadingLinks(true);
    try {
      const msg = await HttpUtil.get(
        `/panel/api/clients/${encodeURIComponent(client.email)}/subPreview`,
        undefined,
        { silent: true },
      ).catch(() => null);
      if (msg?.success && Array.isArray(msg.obj)) {
        const parsed = parseMsg(msg, SubPreviewListSchema, 'clients/subPreview');
        const list = parsed.obj ?? [];
        setItems(list);
        setBaselineKeys(list.map((it) => it.key));
        return;
      }
      if (msg && !msg.success) {
        setItems([]);
        setBaselineKeys([]);
        return;
      }
      const fallbackUrls = await loadClientShareLinks(client, inboundsById);
      const fallbackItems: SubPreviewItem[] = fallbackUrls.map((lk, idx) => {
        const parts = parseLinkParts(lk);
        return {
          key: `legacy:${idx}`,
          kind: 'inbound',
          protocol: parts?.protocol ?? 'vless',
          remark: (parts ? linkMetaText(parts) : '') || `节点链接 #${idx + 1}`,
          address: '',
          port: 0,
          link: lk,
          links: [lk],
        };
      });
      setItems(fallbackItems);
      setBaselineKeys(fallbackItems.map((it) => it.key));
    } finally {
      setLoadingLinks(false);
    }
  }, [client, inboundsById]);

  useEffect(() => {
    let cancelled = false;
    if (!open || !client) {
      setSvg('');
      setItems([]);
      setBaselineKeys([]);
      setDraggingKey(null);
      return () => {
        cancelled = true;
      };
    }

    if (subUrl) {
      QRCode.toString(subUrl, { type: 'svg', margin: 1, width: 200 })
        .then((out) => {
          if (!cancelled) setSvg(out);
        })
        .catch(() => {
          if (!cancelled) setSvg('');
        });
    }

    void loadPreview();

    return () => {
      cancelled = true;
    };
  }, [open, client, subUrl, loadPreview]);

  const allLinks = useMemo(
    () =>
      items
        .flatMap((it) => (it.links && it.links.length > 0 ? it.links : [it.link]))
        .filter(Boolean),
    [items],
  );

  const isOrderDirty = useMemo(() => {
    if (items.length !== baselineKeys.length) return false;
    return items.some((it, idx) => it.key !== baselineKeys[idx]);
  }, [items, baselineKeys]);

  const moveItem = (fromIndex: number, toIndex: number) => {
    if (
      fromIndex === toIndex ||
      fromIndex < 0 ||
      toIndex < 0 ||
      fromIndex >= items.length ||
      toIndex >= items.length
    ) {
      return;
    }
    setItems((prev) => {
      const next = [...prev];
      const [moved] = next.splice(fromIndex, 1);
      next.splice(toIndex, 0, moved);
      return next;
    });
  };

  const handleDropOnKey = (targetKey: string) => {
    if (!draggingKey || draggingKey === targetKey) {
      setDraggingKey(null);
      return;
    }
    const fromIdx = items.findIndex((it) => it.key === draggingKey);
    const toIdx = items.findIndex((it) => it.key === targetKey);
    setDraggingKey(null);
    moveItem(fromIdx, toIdx);
  };

  const handleResetOrder = () => {
    void loadPreview();
  };

  const handleSaveOrder = async () => {
    if (!client || items.length === 0) return;
    setSavingOrder(true);
    try {
      const keys = items.map((it) => it.key);
      const msg = await HttpUtil.post(
        `/panel/api/clients/${encodeURIComponent(client.email)}/subOrder`,
        { keys, applyGlobal },
        JSON_HEADERS,
      );
      if (msg?.success) {
        setBaselineKeys(keys);
      }
    } finally {
      setSavingOrder(false);
    }
  };

  const copyText = async (val: string, tip: string) => {
    if (!val) return;
    const ok = await ClipboardManager.copyText(val);
    if (ok) getMessage().success(tip);
  };

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title={`订阅预览与排序 · ${client?.email ?? ''}`}
      description="下方列表与客户端实际拉取的订阅内容完全同源；直接上下拖拽或点击箭头即可调整订阅节点顺序。"
      className="max-w-2xl"
      footer={
        <>
          {allLinks.length > 0 ? (
            <Button
              variant="secondary"
              onClick={() => copyText(allLinks.join('\n'), '已按当前顺序复制全部节点链接')}
            >
              <Copy className="h-3.5 w-3.5" />
              复制全部节点链接
            </Button>
          ) : null}
          <Button onClick={() => copyText(subUrl, '已复制订阅链接')} disabled={!subUrl}>
            <Copy className="h-3.5 w-3.5" />
            复制订阅地址
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        {subUrl ? (
          <div className="flex flex-col items-center gap-4 sm:flex-row">
            <div
              className="flex h-[168px] w-[168px] shrink-0 items-center justify-center rounded-2xl bg-white p-2 shadow-inner"
              dangerouslySetInnerHTML={{ __html: svg }}
            />
            <div className="w-full flex-1 space-y-2">
              <div className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                聚合订阅 URL
              </div>
              <code className="xmb-inner block break-all p-3 text-xs text-[color:var(--xmb-text)]">
                {subUrl}
              </code>
            </div>
          </div>
        ) : (
          <div className="xmb-inner p-3 text-xs text-[color:var(--xmb-text-muted)]">
            该用户未配置订阅标识（SubID），可在编辑用户时生成后开启聚合订阅。
          </div>
        )}

        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              订阅输出节点预览 ({items.length}) · 支持拖拽排序
            </div>
            {isOrderDirty ? (
              <div className="flex flex-wrap items-center gap-2">
                <label className="inline-flex items-center gap-1.5 text-[11px] text-[color:var(--xmb-text-muted)] cursor-pointer">
                  <input
                    type="checkbox"
                    checked={applyGlobal}
                    onChange={(e) => setApplyGlobal(e.target.checked)}
                    className="accent-[color:var(--xmb-inbound)]"
                  />
                  同步为全局默认顺序
                </label>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={savingOrder}
                  onClick={handleResetOrder}
                >
                  <RotateCcw className="h-3 w-3" />
                  还原
                </Button>
                <Button
                  type="button"
                  size="sm"
                  disabled={savingOrder}
                  onClick={() => void handleSaveOrder()}
                >
                  <Save className="h-3.5 w-3.5" />
                  {savingOrder ? '保存中…' : '保存顺序'}
                </Button>
              </div>
            ) : null}
          </div>

          {loadingLinks ? (
            <div className="py-4 text-center text-xs text-[color:var(--xmb-text-muted)]">
              正在加载实时订阅预览…
            </div>
          ) : items.length === 0 ? (
            <div className="xmb-inner py-4 text-center text-xs text-[color:var(--xmb-text-muted)]">
              当前没有可导出的入站、转发链路或自定义外部链接
            </div>
          ) : (
            <div className="max-h-64 space-y-1.5 overflow-y-auto pr-0.5">
              {items.map((item, idx) => {
                const kMeta = kindBadgeMeta(item.kind);
                const isDragging = draggingKey === item.key;
                const endpoint =
                  item.address && item.port > 0 ? `${item.address}:${item.port}` : '';

                return (
                  <div
                    key={item.key}
                    draggable
                    onDragStart={() => setDraggingKey(item.key)}
                    onDragEnd={() => setDraggingKey(null)}
                    onDragOver={(e) => {
                      e.preventDefault();
                    }}
                    onDrop={(e) => {
                      e.preventDefault();
                      handleDropOnKey(item.key);
                    }}
                    className={`xmb-inner flex items-center justify-between gap-2 px-2.5 py-2 text-xs transition-opacity ${
                      isDragging ? 'opacity-45' : 'opacity-100'
                    }`}
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      <span
                        title="拖拽调整顺序"
                        className="cursor-grab text-[color:var(--xmb-text-muted)] active:cursor-grabbing"
                      >
                        <GripVertical className="h-3.5 w-3.5" />
                      </span>
                      <span className="w-4 shrink-0 font-mono text-[11px] tabular-nums text-[color:var(--xmb-text-muted)]">
                        {idx + 1}
                      </span>
                      <Badge tone={kMeta.tone}>{kMeta.label}</Badge>
                      <Badge tone="neutral">{(item.protocol || 'proxy').toUpperCase()}</Badge>
                      <div className="min-w-0">
                        <div className="truncate font-medium text-[color:var(--xmb-text)]">
                          {item.remark}
                        </div>
                        {endpoint ? (
                          <div className="truncate font-mono text-[10px] text-[color:var(--xmb-text-muted)]">
                            {endpoint}
                          </div>
                        ) : null}
                      </div>
                    </div>

                    <div className="flex shrink-0 items-center gap-0.5">
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        disabled={idx === 0}
                        aria-label={`上移 ${item.remark}`}
                        onClick={() => moveItem(idx, idx - 1)}
                      >
                        <ArrowUp className="h-3.5 w-3.5" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        disabled={idx === items.length - 1}
                        aria-label={`下移 ${item.remark}`}
                        onClick={() => moveItem(idx, idx + 1)}
                      >
                        <ArrowDown className="h-3.5 w-3.5" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        onClick={() =>
                          copyText(
                            (item.links && item.links.length > 0 ? item.links : [item.link]).join(
                              '\n',
                            ),
                            `已复制 ${item.remark}`,
                          )
                        }
                      >
                        <Copy className="h-3.5 w-3.5" />
                        复制
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      </div>
    </Modal>
  );
}
