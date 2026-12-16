import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ArrowUpCircle, RefreshCw, RotateCcw } from 'lucide-react';
import {
  AgentUpgradeBatchStatusSchema,
  type AgentUpgradeBatchItem,
  type AgentUpgradeBatchStatus,
  type Node,
} from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { Badge, type BadgeTone } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Modal } from '@/components/ui/dialog';
import { InnerTile } from '@/components/xmb/GlassCard';
import { Flag } from '@/components/xmb/NodeBadges';

export interface AgentBatchUpgradeModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  nodes: Node[];
  onRefreshNodes: () => void;
}

const ITEM_STATUS_META: Record<string, { label: string; tone: BadgeTone }> = {
  queued: { label: '排队等待名额', tone: 'neutral' },
  upgrading: { label: '下载校验中', tone: 'primary' },
  restarting: { label: '等待重启重连', tone: 'primary' },
  verifying: { label: '20 秒稳定确认中', tone: 'primary' },
  succeeded: { label: '升级成功', tone: 'green' },
  failed: { label: '升级失败', tone: 'red' },
  skipped: { label: '已跳过', tone: 'neutral' },
  unsupported: { label: '需手动重装', tone: 'amber' },
};

function isNodeOutdated(node: Node): boolean {
  const latest = (node.agentLatestVersion ?? '').trim();
  const current = (node.agentVersion ?? '').trim();
  return latest !== '' && current !== '' && current !== latest;
}

function isNodeEligibleDefault(node: Node): boolean {
  return (
    node.mode !== 'local' &&
    node.mode !== 'external' &&
    node.enable &&
    node.status === 'online' &&
    node.agentUpgradeState !== 'unsupported' &&
    node.agentUpgradeState !== 'upgrading' &&
    node.agentUpgradeState !== 'restarting' &&
    node.agentUpgradeState !== 'verifying' &&
    isNodeOutdated(node)
  );
}

export function AgentBatchUpgradeModal({
  open,
  onOpenChange,
  nodes,
  onRefreshNodes,
}: AgentBatchUpgradeModalProps) {
  const agentNodes = useMemo(
    () => nodes.filter((n) => n.mode !== 'local' && n.mode !== 'external'),
    [nodes],
  );

  const [selectedIds, setSelectedIds] = useState<number[]>([]);
  const [batch, setBatch] = useState<AgentUpgradeBatchStatus | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [retrying, setRetrying] = useState(false);
  const [loadingStatus, setLoadingStatus] = useState(false);
  const prevStateRef = useRef<string>('');
  const mountedRef = useRef(true);

  const fetchBatchStatus = useCallback(
    async (batchId?: string) => {
      setLoadingStatus(true);
      try {
        const msg = await HttpUtil.get(
          '/panel/api/nodes/upgradeAgentsStatus',
          batchId ? { batchId } : undefined,
          { silent: true },
        );
        if (!mountedRef.current || !msg?.success) return;
        const parsed = AgentUpgradeBatchStatusSchema.safeParse(msg.obj);
        if (!parsed.success) return;
        const next = parsed.data;
        if (prevStateRef.current === 'running' && next.state === 'completed') {
          onRefreshNodes();
        }
        prevStateRef.current = next.state;
        setBatch(next);
      } finally {
        if (mountedRef.current) setLoadingStatus(false);
      }
    },
    [onRefreshNodes],
  );

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!open) return;
    setSelectedIds(agentNodes.filter(isNodeEligibleDefault).map((n) => n.id));
    void fetchBatchStatus();
  }, [open, agentNodes, fetchBatchStatus]);

  useEffect(() => {
    if (!open || batch?.state !== 'running') return;
    const timer = window.setInterval(() => {
      void fetchBatchStatus(batch.batchId || undefined);
    }, 2500);
    return () => window.clearInterval(timer);
  }, [open, batch?.state, batch?.batchId, fetchBatchStatus]);

  const toggleNode = (id: number) => {
    setSelectedIds((prev) =>
      prev.includes(id) ? prev.filter((item) => item !== id) : [...prev, id],
    );
  };

  const selectOutdatedOnline = () => {
    setSelectedIds(agentNodes.filter(isNodeEligibleDefault).map((n) => n.id));
  };

  const selectAllOnline = () => {
    setSelectedIds(
      agentNodes
        .filter((n) => n.enable && n.status === 'online')
        .map((n) => n.id),
    );
  };

  const handleStartBatch = async () => {
    if (selectedIds.length === 0) {
      getMessage().warning('请先选择需要分批升级的被控节点');
      return;
    }
    setSubmitting(true);
    try {
      const msg = await HttpUtil.post('/panel/api/nodes/upgradeAgentsBatch', {
        nodeIds: selectedIds,
      });
      if (!mountedRef.current) return;
      if (msg?.success) {
        const parsed = AgentUpgradeBatchStatusSchema.safeParse(msg.obj);
        if (parsed.success) {
          prevStateRef.current = parsed.data.state;
          setBatch(parsed.data);
        }
        onRefreshNodes();
      }
    } finally {
      if (mountedRef.current) setSubmitting(false);
    }
  };

  const handleRetryFailed = async () => {
    if (!batch?.batchId) return;
    setRetrying(true);
    try {
      const msg = await HttpUtil.post('/panel/api/nodes/upgradeAgentsBatch/retry', {
        batchId: batch.batchId,
      });
      if (!mountedRef.current) return;
      if (msg?.success) {
        const parsed = AgentUpgradeBatchStatusSchema.safeParse(msg.obj);
        if (parsed.success) {
          prevStateRef.current = parsed.data.state;
          setBatch(parsed.data);
        }
        onRefreshNodes();
      }
    } finally {
      if (mountedRef.current) setRetrying(false);
    }
  };

  const hasBatch = batch != null && batch.batchId !== '' && batch.items.length > 0;
  const completedCount = hasBatch
    ? batch.succeeded + batch.failed + batch.skipped + batch.unsupported
    : 0;

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="Agent 分批升级"
      description="自动、单台与批量升级共用并发名额（默认 3 台）并防重复；名额持续覆盖目标版本 20 秒稳定重连确认或失败/超时。关闭自动升级时手动批量仍可用。"
      className="max-w-3xl"
      footer={
        <>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
          {hasBatch && batch.failed > 0 ? (
            <Button
              variant="secondary"
              disabled={retrying}
              onClick={() => {
                void handleRetryFailed();
              }}
            >
              <RotateCcw className={`h-3.5 w-3.5 ${retrying ? 'animate-spin' : ''}`} />
              {retrying ? '正在重试…' : `重试失败项 (${batch.failed})`}
            </Button>
          ) : null}
          <Button
            disabled={submitting || selectedIds.length === 0}
            onClick={() => {
              void handleStartBatch();
            }}
          >
            <ArrowUpCircle className={`h-3.5 w-3.5 ${submitting ? 'animate-pulse' : ''}`} />
            {submitting ? '正在派发…' : `开始分批升级 (${selectedIds.length})`}
          </Button>
        </>
      }
    >
      <div className="space-y-4 text-xs">
        <InnerTile className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium text-[color:var(--xmb-text)]">共享并发控制</span>
            <Badge tone="primary">
              并发名额 {batch?.activeSlots ?? 0} / {batch?.concurrencyLimit ?? 3}
            </Badge>
            {(batch?.queuedSlots ?? 0) > 0 ? (
              <Badge tone="amber">排队等待 {batch?.queuedSlots ?? 0}</Badge>
            ) : null}
          </div>
          <Button
            variant="ghost"
            size="sm"
            disabled={loadingStatus}
            onClick={() => {
              void fetchBatchStatus(batch?.batchId || undefined);
              onRefreshNodes();
            }}
          >
            <RefreshCw className={`h-3 w-3 ${loadingStatus ? 'animate-spin' : ''}`} />
            刷新进度
          </Button>
        </InnerTile>

        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium text-[color:var(--xmb-text)]">
              选择目标被控节点（共 {agentNodes.length} 台，已选 {selectedIds.length} 台）
            </span>
            <div className="flex flex-wrap items-center gap-1.5">
              <Button variant="secondary" size="sm" onClick={selectOutdatedOnline}>
                全选待升级
              </Button>
              <Button variant="secondary" size="sm" onClick={selectAllOnline}>
                全选在线
              </Button>
              <Button variant="ghost" size="sm" onClick={() => setSelectedIds([])}>
                清空
              </Button>
            </div>
          </div>

          <div className="max-h-52 space-y-1.5 overflow-y-auto pr-1">
            {agentNodes.length === 0 ? (
              <InnerTile className="py-6 text-center text-[color:var(--xmb-text-muted)]">
                暂无可管理的 xmb-agent 被控节点
              </InnerTile>
            ) : (
              agentNodes.map((node) => {
                const checked = selectedIds.includes(node.id);
                const outdated = isNodeOutdated(node);
                const skipHint = !node.enable
                  ? '已停用（将跳过）'
                  : node.status !== 'online'
                    ? '离线（将跳过）'
                    : node.agentUpgradeState === 'unsupported'
                      ? '版本过旧不支持远程升级'
                      : node.agentUpgradeState === 'upgrading' ||
                          node.agentUpgradeState === 'restarting' ||
                          node.agentUpgradeState === 'verifying'
                        ? '正在升级中（将跳过防重复）'
                        : !outdated && node.agentLatestVersion
                          ? '已是最新（将跳过）'
                          : '';
                return (
                  <label
                    key={node.id}
                    className={`flex cursor-pointer items-center justify-between gap-2 rounded-xl border px-3 py-2 transition-colors ${
                      checked
                        ? 'border-[color:var(--xmb-inbound)] bg-[color:var(--xmb-inbound)]/8'
                        : 'border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card-inner)] hover:bg-[color:var(--xmb-card-hover)]'
                    }`}
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      <input
                        type="checkbox"
                        checked={checked}
                        aria-label={`选择节点 ${node.name}`}
                        onChange={() => toggleNode(node.id)}
                        className="h-3.5 w-3.5 accent-[color:var(--xmb-inbound)]"
                      />
                      <Flag code={node.countryCode} />
                      <span className="truncate font-medium text-[color:var(--xmb-text)]">
                        {node.name}
                      </span>
                      <span className="font-mono text-[11px] text-[color:var(--xmb-text-muted)]">
                        {node.agentVersion || '未知'}
                        {node.agentLatestVersion ? ` → ${node.agentLatestVersion}` : ''}
                      </span>
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      {skipHint ? (
                        <Badge
                          tone={
                            node.agentUpgradeState === 'unsupported' ? 'amber' : 'neutral'
                          }
                        >
                          {skipHint}
                        </Badge>
                      ) : (
                        <Badge tone="green">可升级</Badge>
                      )}
                    </div>
                  </label>
                );
              })
            )}
          </div>
        </div>

        {hasBatch && batch ? (
          <div className="space-y-2 border-t border-[color:var(--xmb-border-subtle)] pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-medium text-[color:var(--xmb-text)]">
                  批次进度 ({completedCount}/{batch.total})
                </span>
                <Badge tone={batch.state === 'running' ? 'primary' : 'green'}>
                  {batch.state === 'running' ? '执行中' : '已完成'}
                </Badge>
                {batch.targetVersion ? (
                  <span className="font-mono text-[11px] text-[color:var(--xmb-text-muted)]">
                    目标 v{batch.targetVersion}
                  </span>
                ) : null}
              </div>
              <div className="flex flex-wrap items-center gap-1">
                {batch.queued > 0 ? <Badge tone="neutral">排队 {batch.queued}</Badge> : null}
                {batch.upgrading + batch.restarting + batch.verifying > 0 ? (
                  <Badge tone="primary">
                    进行中 {batch.upgrading + batch.restarting + batch.verifying}
                  </Badge>
                ) : null}
                {batch.succeeded > 0 ? <Badge tone="green">成功 {batch.succeeded}</Badge> : null}
                {batch.failed > 0 ? <Badge tone="red">失败 {batch.failed}</Badge> : null}
                {batch.skipped > 0 ? <Badge tone="neutral">跳过 {batch.skipped}</Badge> : null}
                {batch.unsupported > 0 ? (
                  <Badge tone="amber">不支持 {batch.unsupported}</Badge>
                ) : null}
              </div>
            </div>

            <div className="max-h-56 space-y-1.5 overflow-y-auto pr-1">
              {batch.items.map((item) => (
                <BatchItemRow key={`${batch.batchId}-${item.nodeId}`} item={item} />
              ))}
            </div>
          </div>
        ) : null}
      </div>
    </Modal>
  );
}

function BatchItemRow({ item }: { item: AgentUpgradeBatchItem }) {
  const meta = ITEM_STATUS_META[item.status] ?? { label: item.status, tone: 'neutral' as const };
  return (
    <InnerTile className="space-y-1 px-3 py-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-[color:var(--xmb-text)]">{item.nodeName}</span>
          {item.fromVersion || item.targetVersion ? (
            <span className="font-mono text-[11px] text-[color:var(--xmb-text-muted)]">
              {item.fromVersion || '—'} → {item.targetVersion || '—'}
            </span>
          ) : null}
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {item.rolledBack ? <Badge tone="amber">已自动回滚</Badge> : null}
          <Badge tone={meta.tone}>{meta.label}</Badge>
        </div>
      </div>
      {item.reason ? (
        <div
          className={`break-all text-[11px] ${
            item.status === 'failed'
              ? 'text-[color:var(--xmb-danger)]'
              : 'text-[color:var(--xmb-text-muted)]'
          }`}
        >
          {item.rolledBack ? '回滚原因：' : item.status === 'skipped' ? '跳过原因：' : '原因：'}
          {item.reason}
        </div>
      ) : null}
    </InnerTile>
  );
}
