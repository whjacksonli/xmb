import { useCallback, useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { z } from 'zod';
import { AlertTriangle, ArrowUpCircle, LayoutGrid, List, Plus, RefreshCw, Search } from 'lucide-react';
import { keys } from '@/api/queryKeys';
import { fetchForwardsList } from '@/api/queries/useForwardsQuery';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import {
  AgentNodeProvisionResultSchema,
  NodeInboundSummarySchema,
  type AgentNodeProvisionResult,
  type Node,
  type NodeInboundSummary,
} from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Modal } from '@/components/ui/dialog';
import { GlassCard } from '@/components/xmb/GlassCard';
import { NodeCard, NodeRow, type NodeItemActions } from '@/components/xmb/NodeCard';
import { Flag } from '@/components/xmb/NodeBadges';
import { NodeFormDrawer } from './NodeFormDrawer';
import { NodeInstallModal } from './NodeInstallModal';
import { AgentBatchUpgradeModal } from './AgentBatchUpgradeModal';

export default function NodesPage() {
  const queryClient = useQueryClient();
  const [searchParams, setSearchParams] = useSearchParams();
  const { data: nodes = [], isLoading } = useNodesQuery();

  const [search, setSearch] = useState('');
  const [statusFilter, setStatusFilter] = useState<'all' | 'online' | 'offline'>('all');
  const [countryFilter, setCountryFilter] = useState<string>('');
  const [viewMode, setViewMode] = useState<'grid' | 'list'>('grid');

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerMode, setDrawerMode] = useState<'add' | 'edit'>('add');
  const [editingNode, setEditingNode] = useState<Node | null>(null);

  const [installOpen, setInstallOpen] = useState(false);
  const [installNodeId, setInstallNodeId] = useState<number | null>(null);
  const [provisionInfo, setProvisionInfo] = useState<AgentNodeProvisionResult | null>(null);

  const [syncingId, setSyncingId] = useState<number | null>(null);
  const [batchUpgradeOpen, setBatchUpgradeOpen] = useState(false);
  const [deletingNode, setDeletingNode] = useState<Node | null>(null);
  const [deleteStep, setDeleteStep] = useState<1 | 2>(1);
  const [deleting, setDeleting] = useState(false);

  const refresh = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
    void queryClient.invalidateQueries({ queryKey: keys.inbounds.root() });
    void queryClient.invalidateQueries({ queryKey: keys.forwards.root() });
    void queryClient.invalidateQueries({ queryKey: keys.alerts.root() });
  }, [queryClient]);

  const { data: deletingNodeInbounds = [] } = useQuery({
    queryKey: keys.inbounds.byNode(deletingNode?.id ?? 0),
    queryFn: async (): Promise<NodeInboundSummary[]> => {
      const msg = await HttpUtil.get(
        `/panel/api/inbounds/node/${deletingNode!.id}`,
        undefined,
        { silent: true },
      );
      if (!msg?.success) return [];
      const parsed = parseMsg(msg, z.array(NodeInboundSummarySchema), 'inbounds/node');
      return Array.isArray(parsed.obj) ? parsed.obj : [];
    },
    enabled: deletingNode != null,
    staleTime: 8000,
  });

  const { data: allForwardsForDelete = [] } = useQuery({
    queryKey: keys.forwards.list(),
    queryFn: fetchForwardsList,
    enabled: deletingNode != null,
    staleTime: 8000,
  });

  const affectedForwards = useMemo(() => {
    if (!deletingNode) return [];
    const targetId = deletingNode.id;
    return allForwardsForDelete.filter(
      (f) =>
        f.relayNodeId === targetId ||
        f.landingNodeId === targetId ||
        f.terminalNodeId === targetId,
    );
  }, [allForwardsForDelete, deletingNode]);

  const outdatedAgentCount = useMemo(
    () =>
      nodes.filter(
        (n) =>
          n.mode !== 'local' &&
          n.mode !== 'external' &&
          Boolean(n.agentLatestVersion) &&
          Boolean(n.agentVersion) &&
          n.agentVersion !== n.agentLatestVersion,
      ).length,
    [nodes],
  );

  const countries = useMemo(() => {
    const set = new Set<string>();
    for (const n of nodes) {
      const cc = (n.countryCode || '').trim().toUpperCase();
      if (cc.length === 2) set.add(cc);
    }
    return Array.from(set).sort();
  }, [nodes]);

  const filteredNodes = useMemo(() => {
    const q = search.trim().toLowerCase();
    return nodes.filter((n) => {
      const isOnline =
        n.mode === 'local' ||
        (n.mode === 'external' ? n.enable : n.enable && n.status === 'online');
      if (statusFilter === 'online' && !isOnline) return false;
      if (statusFilter === 'offline' && isOnline) return false;
      if (countryFilter && (n.countryCode || '').toUpperCase() !== countryFilter) return false;
      if (!q) return true;
      return (
        n.name.toLowerCase().includes(q) ||
        (n.publicHost || '').toLowerCase().includes(q) ||
        n.address.toLowerCase().includes(q) ||
        (n.provider || '').toLowerCase().includes(q) ||
        (n.remark || '').toLowerCase().includes(q)
      );
    });
  }, [nodes, statusFilter, countryFilter, search]);

  const openAdd = useCallback(() => {
    setDrawerMode('add');
    setEditingNode(null);
    setDrawerOpen(true);
  }, []);

  useEffect(() => {
    if (searchParams.get('action') === 'add') {
      openAdd();
      const next = new URLSearchParams(searchParams);
      next.delete('action');
      setSearchParams(next, { replace: true });
    }
  }, [searchParams, setSearchParams, openAdd]);

  const openEdit = useCallback((node: Node) => {
    setDrawerMode('edit');
    setEditingNode(node);
    setDrawerOpen(true);
  }, []);

  const openInstall = useCallback(async (node: Node) => {
    const msg = await HttpUtil.get(`/panel/api/nodes/installCommand/${node.id}`);
    if (!msg?.success) return;
    const parsed = parseMsg(msg, AgentNodeProvisionResultSchema, 'nodes/installCommand');
    if (!parsed.obj) return;
    setInstallNodeId(node.id);
    setProvisionInfo(parsed.obj);
    setInstallOpen(true);
  }, []);

  const handleSync = useCallback(
    async (node: Node) => {
      setSyncingId(node.id);
      try {
        const msg = await HttpUtil.post(`/panel/api/nodes/sync/${node.id}`);
        if (msg?.success) refresh();
      } finally {
        setSyncingId(null);
      }
    },
    [refresh],
  );

  const handleToggleEnable = useCallback(
    async (node: Node, next: boolean) => {
      const msg = await HttpUtil.post(`/panel/api/nodes/setEnable/${node.id}`, { enable: next });
      if (msg?.success) refresh();
    },
    [refresh],
  );

  const openDeleteModal = useCallback((node: Node) => {
    setDeleteStep(1);
    setDeletingNode(node);
  }, []);

  const closeDeleteModal = useCallback(() => {
    if (deleting) return;
    setDeletingNode(null);
    setDeleteStep(1);
  }, [deleting]);

  const confirmDelete = async () => {
    if (!deletingNode) return;
    setDeleting(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/del/${deletingNode.id}`, {
        cascade: true,
      });
      if (msg?.success) {
        setDeletingNode(null);
        setDeleteStep(1);
        refresh();
      }
    } finally {
      setDeleting(false);
    }
  };

  const itemActions: NodeItemActions = useMemo(
    () => ({
      onEdit: openEdit,
      onInstall: openInstall,
      onSync: handleSync,
      onToggleEnable: handleToggleEnable,
      onDelete: openDeleteModal,
      syncingId,
    }),
    [openEdit, openInstall, handleSync, handleToggleEnable, openDeleteModal, syncingId],
  );

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-bold text-[color:var(--xmb-text)]">节点集群管理</h1>
          <p className="text-xs text-[color:var(--xmb-text-muted)]">
            主控本机与全部 xmb-agent 被控节点统一管理；点击节点名称或「节点入站与详情」管理其上的入站
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            onClick={() => setBatchUpgradeOpen(true)}
          >
            <ArrowUpCircle className="h-3.5 w-3.5" />
            批量升级 Agent
            {outdatedAgentCount > 0 ? (
              <span className="rounded-full bg-[color:var(--xmb-warn)]/20 px-1.5 py-0.2 text-[10px] font-semibold text-[color:var(--xmb-warn)] tabular-nums">
                {outdatedAgentCount}
              </span>
            ) : null}
          </Button>
          <Button variant="secondary" size="sm" onClick={refresh}>
            <RefreshCw className="h-3.5 w-3.5" />
            刷新
          </Button>
          <Button size="sm" onClick={openAdd}>
            <Plus className="h-4 w-4" />
            新增节点
          </Button>
        </div>
      </div>

      <GlassCard className="flex flex-wrap items-center justify-between gap-3 p-3">
        <div className="flex flex-wrap items-center gap-1.5">
          {(
            [
              ['all', '全部节点'],
              ['online', '在线'],
              ['offline', '离线/停用'],
            ] as const
          ).map(([key, label]) => (
            <button
              key={key}
              type="button"
              onClick={() => setStatusFilter(key)}
              className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                statusFilter === key
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'bg-[color:var(--xmb-card-inner)] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)]'
              }`}
            >
              {label}
            </button>
          ))}

          {countries.length > 0 ? (
            <div className="ml-1 flex flex-wrap items-center gap-1 border-l border-[color:var(--xmb-border-subtle)] pl-2.5">
              {countries.map((cc) => (
                <button
                  key={cc}
                  type="button"
                  onClick={() => setCountryFilter((prev) => (prev === cc ? '' : cc))}
                  className={`inline-flex items-center gap-1 rounded-full px-2.5 py-0.5 text-[11px] font-medium cursor-pointer ${
                    countryFilter === cc
                      ? 'bg-[color:var(--xmb-traffic)] text-white'
                      : 'bg-[color:var(--xmb-card-inner)] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)]'
                  }`}
                >
                  <Flag code={cc} className="text-[11px]" />
                  {cc}
                </button>
              ))}
            </div>
          ) : null}
        </div>

        <div className="flex items-center gap-2">
          <div className="relative w-52 sm:w-64">
            <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-[color:var(--xmb-text-muted)]" />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索名称、地址、厂商..."
              className="h-8 pl-8 text-xs"
            />
          </div>

          <div className="xmb-inner inline-flex p-0.5">
            <button
              type="button"
              aria-label="卡片视图"
              onClick={() => setViewMode('grid')}
              className={`rounded-md p-1.5 cursor-pointer ${
                viewMode === 'grid'
                  ? 'bg-[color:var(--xmb-card-solid)] text-[color:var(--xmb-text)] shadow-2xs'
                  : 'text-[color:var(--xmb-text-muted)]'
              }`}
            >
              <LayoutGrid className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              aria-label="列表视图"
              onClick={() => setViewMode('list')}
              className={`rounded-md p-1.5 cursor-pointer ${
                viewMode === 'list'
                  ? 'bg-[color:var(--xmb-card-solid)] text-[color:var(--xmb-text)] shadow-2xs'
                  : 'text-[color:var(--xmb-text-muted)]'
              }`}
            >
              <List className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </GlassCard>

      {isLoading ? (
        <GlassCard className="py-12 text-center text-sm text-[color:var(--xmb-text-muted)]">
          正在加载节点列表…
        </GlassCard>
      ) : viewMode === 'grid' ? (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {filteredNodes.map((node) => (
            <NodeCard key={node.id} node={node} actions={itemActions} />
          ))}
        </div>
      ) : (
        <GlassCard className="overflow-x-auto p-0">
          <table className="w-full text-left text-sm">
            <thead>
              <tr className="border-b border-[color:var(--xmb-border-subtle)] text-xs text-[color:var(--xmb-text-muted)]">
                <th className="px-3.5 py-2.5 font-medium">节点</th>
                <th className="px-3.5 py-2.5 font-medium">地址 / 厂商</th>
                <th className="px-3.5 py-2.5 font-medium">周期流量 / 额度</th>
                <th className="px-3.5 py-2.5 font-medium">入站与在线</th>
                <th className="px-3.5 py-2.5 font-medium">实时速率</th>
                <th className="px-3.5 py-2.5 font-medium">同步</th>
                <th className="px-3.5 py-2.5 text-right font-medium">操作</th>
              </tr>
            </thead>
            <tbody>
              {filteredNodes.map((node) => (
                <NodeRow key={node.id} node={node} actions={itemActions} />
              ))}
            </tbody>
          </table>
        </GlassCard>
      )}

      <NodeFormDrawer
        open={drawerOpen}
        onOpenChange={setDrawerOpen}
        mode={drawerMode}
        node={editingNode}
        onSaved={(provision) => {
          refresh();
          if (provision?.node && provision.node.mode !== 'external' && provision.installCommand) {
            setInstallNodeId(provision.node.id);
            setProvisionInfo(provision);
            setInstallOpen(true);
          }
        }}
      />

      <NodeInstallModal
        open={installOpen}
        onOpenChange={setInstallOpen}
        nodeId={installNodeId}
        info={provisionInfo}
        onUpdatedInfo={(next) => {
          setProvisionInfo(next);
          refresh();
        }}
      />

      <AgentBatchUpgradeModal
        open={batchUpgradeOpen}
        onOpenChange={setBatchUpgradeOpen}
        nodes={nodes}
        onRefreshNodes={refresh}
      />

      <Modal
        open={deletingNode != null}
        onOpenChange={(open) => {
          if (!open) closeDeleteModal();
        }}
        title={
          deleteStep === 1
            ? `删除节点「${deletingNode?.name ?? ''}」`
            : `再次确认彻底删除「${deletingNode?.name ?? ''}」`
        }
        description={
          deleteStep === 1
            ? '请先核对该节点关联的入站与转发规则影响范围，级联删除后不可恢复。'
            : '此操作将在同一事务内永久清理该节点及其关联入站、本机与上游转发规则，且无法撤销。'
        }
        footer={
          deleteStep === 1 ? (
            <>
              <Button variant="secondary" onClick={closeDeleteModal}>
                取消
              </Button>
              <Button variant="danger" onClick={() => setDeleteStep(2)}>
                下一步：确认级联删除
              </Button>
            </>
          ) : (
            <>
              <Button
                variant="secondary"
                disabled={deleting}
                onClick={() => setDeleteStep(1)}
              >
                上一步
              </Button>
              <Button variant="secondary" disabled={deleting} onClick={closeDeleteModal}>
                取消
              </Button>
              <Button variant="danger" disabled={deleting} onClick={confirmDelete}>
                {deleting ? '正在删除…' : '确认彻底删除'}
              </Button>
            </>
          )
        }
      >
        {deleteStep === 1 ? (
          <div className="space-y-3 text-xs">
            <div className="xmb-inner space-y-2 p-3">
              <div className="font-medium text-[color:var(--xmb-text)]">
                将一并级联删除的关联资源：
              </div>
              <ul className="list-disc space-y-1 pl-4 text-[color:var(--xmb-text-muted)]">
                <li>
                  关联入站：
                  <span className="font-semibold text-[color:var(--xmb-text)]">
                    {Math.max(deletingNode?.inboundCount ?? 0, deletingNodeInbounds.length)}
                  </span>{' '}
                  个（含用户挂载绑定与回落规则）
                  {deletingNodeInbounds.length > 0 ? (
                    <div className="mt-1 flex flex-wrap gap-1">
                      {deletingNodeInbounds.slice(0, 6).map((ib) => (
                        <span
                          key={ib.id}
                          className="rounded bg-[color:var(--xmb-card-solid)] px-1.5 py-0.5 font-mono text-[11px] text-[color:var(--xmb-text)]"
                        >
                          {ib.remark || ib.tag}:{ib.port}
                        </span>
                      ))}
                      {deletingNodeInbounds.length > 6 ? (
                        <span className="text-[11px]">等 {deletingNodeInbounds.length} 个</span>
                      ) : null}
                    </div>
                  ) : null}
                </li>
                <li>
                  本节点中转及指向该节点的上游转发：
                  <span className="font-semibold text-[color:var(--xmb-text)]">
                    {Math.max(deletingNode?.forwardCount ?? 0, affectedForwards.length)}
                  </span>{' '}
                  条（上游在线中转机的对应转发端口将自动热移除）
                  {affectedForwards.length > 0 ? (
                    <div className="mt-1 flex flex-wrap gap-1">
                      {affectedForwards.slice(0, 6).map((fwd) => (
                        <span
                          key={fwd.id}
                          className="rounded bg-[color:var(--xmb-card-solid)] px-1.5 py-0.5 font-mono text-[11px] text-[color:var(--xmb-text)]"
                        >
                          {fwd.remark || `fwd-${fwd.id}`} (:{fwd.listenPort})
                        </span>
                      ))}
                      {affectedForwards.length > 6 ? (
                        <span className="text-[11px]">等 {affectedForwards.length} 条</span>
                      ) : null}
                    </div>
                  ) : null}
                </li>
                <li>节点的独立出站分流配置、防火墙规则组与周期流量记录</li>
              </ul>
            </div>
            <p className="text-[color:var(--xmb-text-muted)]">
              若远端服务器仍在运行 `xmb-agent.service`，可在删除后登录服务器执行卸载命令清理。
            </p>
          </div>
        ) : (
          <div className="rounded-xl border border-[color:var(--xmb-danger)]/40 bg-[color:var(--xmb-danger)]/10 p-3 text-xs text-[color:var(--xmb-danger)]">
            <div className="flex items-start gap-2">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
              <div className="space-y-1">
                <div className="font-semibold">
                  即将彻底删除节点「{deletingNode?.name ?? ''}」且不可恢复
                </div>
                <div>
                  共清理 {Math.max(deletingNode?.inboundCount ?? 0, deletingNodeInbounds.length)} 个入站、
                  {Math.max(deletingNode?.forwardCount ?? 0, affectedForwards.length)} 条关联转发规则（不会删除全局订阅用户本身）。
                </div>
              </div>
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
