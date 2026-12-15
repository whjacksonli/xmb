import { useCallback, useMemo, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowLeft,
  ChevronLeft,
  ChevronRight,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  RotateCw,
  Terminal,
  Trash2,
} from 'lucide-react';
import { keys } from '@/api/queryKeys';
import { useForwardsQuery } from '@/api/queries/useForwardsQuery';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import {
  AgentNodeProvisionResultSchema,
  NodeInboundSummarySchema,
  type AgentNodeProvisionResult,
  type NodeInboundSummary,
} from '@/generated/zod';
import type { RawInboundRow } from '@/lib/xray/inbound-form-adapter';
import { HttpUtil, SizeFormatter } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { parseMsg } from '@/utils/zodValidate';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Modal } from '@/components/ui/dialog';
import { GlassCard, InnerTile } from '@/components/xmb/GlassCard';
import { MetricBar } from '@/components/xmb/MetricBar';
import { StatCard } from '@/components/xmb/StatCard';
import {
  Flag,
  ProtoTag,
  RoleBadge,
  StatusDot,
  nodeSyncBadge,
  nodeTrafficUsed,
} from '@/components/xmb/NodeBadges';
import { NodeFormDrawer } from './NodeFormDrawer';
import { NodeInstallModal } from './NodeInstallModal';
import { NodeInboundDrawer } from './NodeInboundDrawer';
import { NodeRoutingTab } from './NodeRoutingTab';
import { NodeRealityTab, type RealityPresetSelection } from './NodeRealityTab';
import { NodeAgentLogsTab } from './NodeAgentLogsTab';
import { NodeFirewallTab } from './NodeFirewallTab';
import { NodeForwardsTab } from './NodeForwardsTab';

type InboundListItem = NodeInboundSummary;

interface InboundFullDetail extends RawInboundRow {
  id: number;
}

function parseStreamLabel(raw: unknown): { network: string; security: string } {
  if (!raw) return { network: 'tcp', security: 'none' };
  try {
    const obj = (typeof raw === 'string' ? JSON.parse(raw) : raw) as {
      network?: string;
      security?: string;
    };
    return {
      network: obj?.network || 'tcp',
      security: obj?.security || 'none',
    };
  } catch {
    return { network: 'tcp', security: 'none' };
  }
}

export default function NodeDetailPage() {
  const { id, tab } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const nodeId = Number(id) || 0;

  const { data: nodes = [] } = useNodesQuery();
  const { data: forwards = [] } = useForwardsQuery();
  const currentNodeIndex = useMemo(
    () => nodes.findIndex((n) => n.id === nodeId),
    [nodes, nodeId],
  );
  const node = currentNodeIndex >= 0 ? nodes[currentNodeIndex] : null;
  const nodeForwardCount = useMemo(() => {
    if (!node) return 0;
    return forwards.filter((f) => f.relayNodeId === node.id || f.landingNodeId === node.id).length;
  }, [forwards, node]);

  const inboundsQuery = useQuery({
    queryKey: keys.inbounds.byNode(nodeId),
    enabled: nodeId > 0 && node?.mode !== 'external',
    queryFn: async (): Promise<InboundListItem[]> => {
      const msg = await HttpUtil.get(`/panel/api/inbounds/node/${nodeId}`, undefined, {
        silent: true,
      });
      if (!msg?.success || !Array.isArray(msg.obj)) return [];
      const out: InboundListItem[] = [];
      for (const item of msg.obj) {
        const parsed = NodeInboundSummarySchema.safeParse(item);
        if (parsed.success) {
          out.push(parsed.data);
        }
      }
      return out;
    },
    staleTime: 8000,
    refetchInterval: 15000,
  });

  const nodeInbounds = useMemo(() => inboundsQuery.data ?? [], [inboundsQuery.data]);

  const rankedInbounds = useMemo(() => {
    return [...nodeInbounds].sort(
      (a, b) => (b.up || 0) + (b.down || 0) - ((a.up || 0) + (a.down || 0)),
    );
  }, [nodeInbounds]);

  const [editNodeOpen, setEditNodeOpen] = useState(false);
  const [installOpen, setInstallOpen] = useState(false);
  const [provisionInfo, setProvisionInfo] = useState<AgentNodeProvisionResult | null>(null);
  const [syncing, setSyncing] = useState(false);
  const [restartingXray, setRestartingXray] = useState(false);
  const [resettingPeriod, setResettingPeriod] = useState(false);

  const [inboundDrawerOpen, setInboundDrawerOpen] = useState(false);
  const [editingInbound, setEditingInbound] = useState<InboundFullDetail | null>(null);
  const [loadingInboundId, setLoadingInboundId] = useState<number | null>(null);
  const [realityPreset, setRealityPreset] = useState<RealityPresetSelection | null>(null);
  const [deletingInbound, setDeletingInbound] = useState<InboundListItem | null>(null);

  const activeTab = tab || 'overview';

  const refreshAll = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
    void queryClient.invalidateQueries({ queryKey: keys.inbounds.root() });
    void queryClient.invalidateQueries({ queryKey: keys.forwards.root() });
    void queryClient.invalidateQueries({ queryKey: keys.alerts.root() });
  }, [queryClient]);

  const openEditInbound = async (ib: InboundListItem) => {
    if (loadingInboundId != null) return;
    setLoadingInboundId(ib.id);
    try {
      const msg = await HttpUtil.get<InboundFullDetail>(`/panel/api/inbounds/get/${ib.id}`);
      if (!msg?.success || !msg.obj) {
        getMessage().error(msg?.msg || '读取入站完整配置失败');
        return;
      }
      setEditingInbound(msg.obj);
      setRealityPreset(null);
      setInboundDrawerOpen(true);
    } finally {
      setLoadingInboundId(null);
    }
  };

  const jumpToNode = (targetId: number) => {
    navigate(`/nodes/${targetId}/${activeTab}`);
  };

  const handleSync = async () => {
    if (!node) return;
    setSyncing(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/sync/${node.id}`);
      if (msg?.success) refreshAll();
    } finally {
      setSyncing(false);
    }
  };

  const handleRestartXray = async () => {
    if (!node) return;
    setRestartingXray(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/restartXray/${node.id}`);
      if (msg?.success) refreshAll();
    } finally {
      setRestartingXray(false);
    }
  };

  const handleResetPeriodTraffic = async () => {
    if (!node) return;
    setResettingPeriod(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/resetPeriodTraffic/${node.id}`);
      if (msg?.success) refreshAll();
    } finally {
      setResettingPeriod(false);
    }
  };

  const openInstall = async () => {
    if (!node) return;
    const msg = await HttpUtil.get(`/panel/api/nodes/installCommand/${node.id}`);
    if (!msg?.success) return;
    const parsed = parseMsg(msg, AgentNodeProvisionResultSchema, 'nodes/installCommand');
    if (parsed.obj) {
      setProvisionInfo(parsed.obj);
      setInstallOpen(true);
    }
  };

  const handleRotateToken = async () => {
    if (!node) return;
    const msg = await HttpUtil.post(`/panel/api/nodes/rotateToken/${node.id}`);
    if (!msg?.success) return;
    const parsed = parseMsg(msg, AgentNodeProvisionResultSchema, 'nodes/rotateToken');
    if (parsed.obj) {
      setProvisionInfo(parsed.obj);
      setInstallOpen(true);
      refreshAll();
    }
  };

  const toggleInboundEnable = async (ib: InboundListItem, next: boolean) => {
    const msg = await HttpUtil.post(`/panel/api/inbounds/setEnable/${ib.id}`, { enable: next });
    if (msg?.success) refreshAll();
  };

  const resetInboundTraffic = async (ib: InboundListItem) => {
    const msg = await HttpUtil.post(`/panel/api/inbounds/${ib.id}/resetTraffic`);
    if (msg?.success) refreshAll();
  };

  const confirmDeleteInbound = async () => {
    if (!deletingInbound) return;
    const msg = await HttpUtil.post(`/panel/api/inbounds/del/${deletingInbound.id}`);
    if (msg?.success) {
      setDeletingInbound(null);
      refreshAll();
    }
  };

  if (!node) {
    return (
      <GlassCard className="space-y-3 py-12 text-center">
        <p className="text-sm text-[color:var(--xmb-text-muted)]">正在加载节点或节点不存在</p>
        <Button asChild variant="secondary" size="sm">
          <Link to="/nodes">返回节点列表</Link>
        </Button>
      </GlassCard>
    );
  }

  const isLocal = node.mode === 'local';
  const isExternal = node.mode === 'external';
  const effectiveTab =
    isExternal && activeTab !== 'overview' && activeTab !== 'forwards'
      ? 'overview'
      : activeTab;
  const used = nodeTrafficUsed(node);
  const syncInfo = nodeSyncBadge(node);
  const quotaPct =
    node.quotaBytes > 0 ? Math.min(100, Math.round((used / node.quotaBytes) * 100)) : 0;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <Button asChild variant="ghost" size="icon" aria-label="返回节点列表">
            <Link to="/nodes">
              <ArrowLeft className="h-4 w-4" />
            </Link>
          </Button>
          <StatusDot status={node.status} enable={node.enable} />
          <Flag code={node.countryCode} />
          <h1 className="text-lg font-bold text-[color:var(--xmb-text)]">{node.name}</h1>
          <RoleBadge role={node.role} isLocal={isLocal} isExternal={isExternal} />
          <Badge tone={syncInfo.tone}>{syncInfo.label}</Badge>
          {node.os ? (
            <span className="text-xs text-[color:var(--xmb-text-muted)]">· {node.os}</span>
          ) : null}
          {node.provider ? (
            <span className="text-xs text-[color:var(--xmb-text-muted)]">· {node.provider}</span>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {nodes.length > 1 ? (
            <div className="flex items-center gap-1 rounded-[10px] border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card-inner)] px-1 py-0.5">
              <Button
                variant="ghost"
                size="icon"
                className="h-7 w-7"
                disabled={currentNodeIndex <= 0}
                aria-label="上一个节点"
                onClick={() => {
                  if (currentNodeIndex > 0) jumpToNode(nodes[currentNodeIndex - 1].id);
                }}
              >
                <ChevronLeft className="h-3.5 w-3.5" />
              </Button>
              <NativeSelect
                value={String(node.id)}
                aria-label="切换节点"
                onChange={(e) => jumpToNode(Number(e.target.value))}
                className="h-7 w-36 border-none bg-transparent px-1.5 py-0 text-xs focus:ring-0"
              >
                {nodes.map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.name}
                  </option>
                ))}
              </NativeSelect>
              <Button
                variant="ghost"
                size="icon"
                className="h-7 w-7"
                disabled={currentNodeIndex >= nodes.length - 1}
                aria-label="下一个节点"
                onClick={() => {
                  if (currentNodeIndex < nodes.length - 1) {
                    jumpToNode(nodes[currentNodeIndex + 1].id);
                  }
                }}
              >
                <ChevronRight className="h-3.5 w-3.5" />
              </Button>
            </div>
          ) : null}

          {!isExternal ? (
            <Button
              variant="secondary"
              size="sm"
              disabled={restartingXray}
              onClick={() => {
                void handleRestartXray();
              }}
            >
              <RotateCw className={`h-3.5 w-3.5 ${restartingXray ? 'animate-spin' : ''}`} />
              重启 Xray
            </Button>
          ) : null}
          {!isExternal ? (
            <Button variant="secondary" size="sm" disabled={syncing} onClick={handleSync}>
              <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
              {isLocal ? '应用本机' : '立即同步'}
            </Button>
          ) : null}
          {!isLocal && !isExternal ? (
            <Button variant="secondary" size="sm" onClick={openInstall}>
              <Terminal className="h-3.5 w-3.5" />
              安装命令
            </Button>
          ) : null}
          <Button variant="secondary" size="sm" onClick={() => setEditNodeOpen(true)}>
            <Pencil className="h-3.5 w-3.5" />
            节点属性
          </Button>
        </div>
      </div>

      {isExternal ? (
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
          <StatCard
            label="对外连接地址"
            value={node.publicHost || node.address || '—'}
            subtitle="订阅入口与多跳转发接入地址"
            accentVar="var(--xmb-forward)"
          />
          <StatCard
            label="前置转发规则"
            value={nodeForwardCount}
            unit="条"
            subtitle="支持嵌套转发至其他前置机或受控节点"
            accentVar="var(--xmb-inbound)"
          />
          <StatCard
            label="托管模式"
            value="手动前置机"
            subtitle="不安装任何软件 · 主控不连接不探测"
            accentVar="var(--xmb-traffic)"
          />
        </div>
      ) : (
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
          <StatCard
            label="周期已用流量"
            value={SizeFormatter.sizeFormat(used)}
            subtitle={
              node.quotaBytes > 0
                ? `额度 ${SizeFormatter.sizeFormat(node.quotaBytes)} (${quotaPct}%) · 每月 ${node.quotaResetDay || 1} 日重置`
                : '未设月度限额'
            }
            accentVar="var(--xmb-traffic)"
          />
          <StatCard
            label="实时速率"
            value={SizeFormatter.speedFormat((node.liveUp || 0) + (node.liveDown || 0))}
            subtitle={`↑ ${SizeFormatter.speedFormat(node.liveUp || 0)} · ↓ ${SizeFormatter.speedFormat(node.liveDown || 0)}`}
            accentVar="var(--xmb-up)"
          />
          <StatCard
            label="节点入站"
            value={nodeInbounds.length}
            unit="个"
            subtitle="承载代理连接"
            accentVar="var(--xmb-inbound)"
          />
          <StatCard
            label="在线 / 关联用户"
            value={`${node.onlineCount || 0}/${node.clientCount || 0}`}
            subtitle={`活跃 ${node.activeCount || 0} · 耗尽 ${node.depletedCount || 0}`}
            accentVar="var(--xmb-user)"
          />
          <StatCard
            label="Xray 核心"
            value={node.xrayVersion || '—'}
            subtitle={
              isLocal
                ? `状态：${node.xrayState || 'running'}`
                : `已应用 rev ${node.appliedRev}/${node.configRev}`
            }
            accentVar="var(--xmb-forward)"
            className="col-span-2 sm:col-span-1"
          />
        </div>
      )}

      <Tabs
        value={effectiveTab}
        onValueChange={(next) => navigate(`/nodes/${node.id}/${next}`, { replace: true })}
      >
        <TabsList className="flex-wrap">
          <TabsTrigger value="overview">概览</TabsTrigger>
          {!isExternal ? (
            <TabsTrigger value="inbounds">入站 ({nodeInbounds.length})</TabsTrigger>
          ) : null}
          {!isExternal ? <TabsTrigger value="routing">出站与分流</TabsTrigger> : null}
          <TabsTrigger value="forwards">转发 ({nodeForwardCount})</TabsTrigger>
          {!isExternal ? <TabsTrigger value="firewall">防火墙</TabsTrigger> : null}
          {!isExternal ? <TabsTrigger value="reality">REALITY 探测</TabsTrigger> : null}
          {!isExternal ? <TabsTrigger value="agent">日志/Agent</TabsTrigger> : null}
        </TabsList>

        <TabsContent value="overview">
          {isExternal ? (
            <GlassCard className="space-y-3 p-4">
              <div className="flex items-center justify-between">
                <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">前置机档案</h3>
                <div className="flex items-center gap-2">
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => navigate(`/nodes/${node.id}/forwards`)}
                  >
                    管理前置转发
                  </Button>
                  <Button variant="ghost" size="sm" onClick={() => setEditNodeOpen(true)}>
                    编辑属性
                  </Button>
                </div>
              </div>
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">对外连接地址</div>
                  <div className="mt-1 font-mono text-sm">
                    {node.publicHost || node.address || '—'}
                  </div>
                </InnerTile>
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">运行说明</div>
                  <div className="mt-1 text-xs text-[color:var(--xmb-text-muted)]">
                    实际端口转发由你在机器上自行维护（如 nftables / haproxy），面板仅用于链路编排与订阅生成。
                  </div>
                </InnerTile>
                <InnerTile className="sm:col-span-2">
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">备注</div>
                  <div className="mt-1 text-sm">{node.remark || '无备注'}</div>
                </InnerTile>
              </div>
            </GlassCard>
          ) : (
            <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
            <GlassCard className="space-y-3 p-4 lg:col-span-7">
              <div className="flex items-center justify-between">
                <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">节点基础档案</h3>
                <Button variant="ghost" size="sm" onClick={() => setEditNodeOpen(true)}>
                  编辑属性
                </Button>
              </div>
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">对外连接地址</div>
                  <div className="mt-1 font-mono text-sm">
                    {node.publicHost ||
                      node.address ||
                      node.remoteIp ||
                      (isLocal ? '主控本机' : '待上报')}
                  </div>
                </InnerTile>
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">
                    远端握手 IP / 延迟
                  </div>
                  <div className="mt-1 font-mono text-sm tabular-nums">
                    {isLocal
                      ? '127.0.0.1（本机）'
                      : `${node.remoteIp || '—'}${node.latencyMs > 0 ? ` · ${node.latencyMs} ms` : ''}`}
                  </div>
                </InnerTile>
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">防火墙后端</div>
                  <div className="mt-1 text-sm">{node.firewallBackend || '未上报'}</div>
                </InnerTile>
                <InnerTile>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">Agent 运行时</div>
                  <div className="mt-1 font-mono text-sm">
                    {isLocal ? '内置 Local Runtime' : node.agentVersion || '—'}
                  </div>
                </InnerTile>
                <InnerTile className="sm:col-span-2 space-y-2">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="text-[color:var(--xmb-text-muted)]">
                      月度流量统计（每月 {node.quotaResetDay || 1} 日自动清零
                      {node.quotaBytes > 0
                        ? ` · 超额动作：${node.quotaAction === 'disable' ? '自动停用入站与转发' : '仅面板告警'}`
                        : ''}
                      ）
                    </span>
                    <div className="flex items-center gap-2">
                      <span className="font-mono tabular-nums">
                        {SizeFormatter.sizeFormat(used)}
                        {node.quotaBytes > 0
                          ? ` / ${SizeFormatter.sizeFormat(node.quotaBytes)}`
                          : ' / 不限'}
                      </span>
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={resettingPeriod}
                        onClick={() => void handleResetPeriodTraffic()}
                      >
                        <RotateCcw
                          className={`h-3 w-3 ${resettingPeriod ? 'animate-spin' : ''}`}
                        />
                        重置周期流量
                      </Button>
                    </div>
                  </div>
                  {node.quotaBytes > 0 ? <MetricBar used={used} total={node.quotaBytes} /> : null}
                  {node.quotaExceeded ? (
                    <div className="rounded-lg bg-[color:var(--xmb-danger)]/10 px-2.5 py-1.5 text-xs text-[color:var(--xmb-danger)]">
                      该节点因达到月度流量配额已暂停全部入站与转发，可点击「重置周期流量」或调高配额立即恢复。
                    </div>
                  ) : null}
                </InnerTile>
                <InnerTile className="sm:col-span-2">
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">备注</div>
                  <div className="mt-1 text-sm">{node.remark || '无备注'}</div>
                </InnerTile>
              </div>
            </GlassCard>

            <GlassCard className="space-y-3 p-4 lg:col-span-5">
              <div className="flex items-center justify-between">
                <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
                  本节点入站流量排行
                </h3>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => navigate(`/nodes/${node.id}/inbounds`)}
                >
                  管理入站
                </Button>
              </div>

              {rankedInbounds.length === 0 ? (
                <InnerTile className="py-8 text-center text-xs text-[color:var(--xmb-text-muted)]">
                  尚未创建入站
                </InnerTile>
              ) : (
                <div className="space-y-2">
                  {rankedInbounds.slice(0, 6).map((ib) => {
                    const totalIb = (ib.up || 0) + (ib.down || 0);
                    const fallbackStream = parseStreamLabel(ib.streamSettings);
                    const network = ib.network || fallbackStream.network;
                    const security = ib.security || fallbackStream.security;
                    return (
                      <InnerTile
                        key={ib.id}
                        className="flex items-center justify-between gap-2 px-3 py-2 text-xs"
                      >
                        <div className="min-w-0 space-y-0.5">
                          <div className="truncate font-medium text-[color:var(--xmb-text)]">
                            {ib.remark || ib.tag || `:${ib.port}`}
                          </div>
                          <ProtoTag
                            protocol={ib.protocol || 'vless'}
                            network={network}
                            security={security}
                          />
                        </div>
                        <span className="shrink-0 font-mono font-medium tabular-nums text-[color:var(--xmb-text)]">
                          {SizeFormatter.sizeFormat(totalIb)}
                        </span>
                      </InnerTile>
                    );
                  })}
                </div>
              )}
            </GlassCard>
          </div>
          )}
        </TabsContent>

        <TabsContent value="inbounds">
          <div className="space-y-3">
            <div className="flex items-center justify-between">
              <p className="text-xs text-[color:var(--xmb-text-muted)]">
                在此节点创建入站后，前往「用户」页勾选该入站即可把客户端挂载上来并输出订阅链接
              </p>
              <Button
                size="sm"
                onClick={() => {
                  setEditingInbound(null);
                  setRealityPreset(null);
                  setInboundDrawerOpen(true);
                }}
              >
                <Plus className="h-4 w-4" />
                新建入站
              </Button>
            </div>

            {nodeInbounds.length === 0 ? (
              <GlassCard className="flex flex-col items-center justify-center gap-3 py-12 text-center">
                <p className="text-sm text-[color:var(--xmb-text-muted)]">
                  该节点尚无入站配置
                </p>
                <Button
                  size="sm"
                  onClick={() => {
                    setEditingInbound(null);
                    setRealityPreset(null);
                    setInboundDrawerOpen(true);
                  }}
                >
                  <Plus className="h-4 w-4" />
                  创建第一个入站
                </Button>
              </GlassCard>
            ) : (
              <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                {nodeInbounds.map((ib) => {
                  const fallbackStream = parseStreamLabel(ib.streamSettings);
                  const network = ib.network || fallbackStream.network;
                  const security = ib.security || fallbackStream.security;
                  const ibTraffic = (ib.up || 0) + (ib.down || 0);
                  const clientTotal = ib.clientCount ?? 0;
                  return (
                    <GlassCard key={ib.id} className="flex flex-col justify-between gap-3 p-4">
                      <div className="flex items-start justify-between gap-2">
                        <div className="space-y-1">
                          <div className="flex items-center gap-2">
                            <span className="font-semibold text-[color:var(--xmb-text)]">
                              {ib.remark || ib.tag || `入站 #${ib.id}`}
                            </span>
                            <span className="rounded-md bg-[color:var(--xmb-card-inner)] px-1.5 py-0.5 font-mono text-xs tabular-nums text-[color:var(--xmb-text-muted)]">
                              :{ib.port}
                            </span>
                          </div>
                          <ProtoTag
                            protocol={ib.protocol || 'vless'}
                            network={network}
                            security={security}
                          />
                        </div>
                        <Switch
                          checked={ib.enable ?? true}
                          aria-label={`开关入站 ${ib.remark || ib.port}`}
                          onCheckedChange={(checked) => {
                            void toggleInboundEnable(ib, checked);
                          }}
                        />
                      </div>

                      <div className="grid grid-cols-2 gap-2 text-xs">
                        <InnerTile className="flex items-center justify-between">
                          <span className="text-[color:var(--xmb-text-muted)]">累计流量</span>
                          <span className="font-medium tabular-nums">
                            {SizeFormatter.sizeFormat(ibTraffic)}
                          </span>
                        </InnerTile>
                        <InnerTile className="flex items-center justify-between">
                          <span className="text-[color:var(--xmb-text-muted)]">挂载客户端</span>
                          <span className="font-medium tabular-nums">{clientTotal} 个</span>
                        </InnerTile>
                      </div>

                      <div className="flex items-center justify-end gap-1 border-t border-[color:var(--xmb-border-subtle)] pt-2">
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => {
                            void resetInboundTraffic(ib);
                          }}
                        >
                          <RotateCcw className="h-3.5 w-3.5" />
                          清零流量
                        </Button>
                        <Button
                          variant="secondary"
                          size="sm"
                          disabled={loadingInboundId === ib.id}
                          onClick={() => {
                            void openEditInbound(ib);
                          }}
                        >
                          <Pencil className="h-3.5 w-3.5" />
                          {loadingInboundId === ib.id ? '读取中…' : '编辑'}
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          aria-label="删除入站"
                          onClick={() => setDeletingInbound(ib)}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                        </Button>
                      </div>
                    </GlassCard>
                  );
                })}
              </div>
            )}
          </div>
        </TabsContent>

        <TabsContent value="routing">
          <NodeRoutingTab nodeId={node.id} isLocalNode={isLocal} onSynced={refreshAll} />
        </TabsContent>

        <TabsContent value="forwards">
          <NodeForwardsTab node={node} nodes={nodes} onUpdated={refreshAll} />
        </TabsContent>

        <TabsContent value="firewall">
          <NodeFirewallTab node={node} onUpdated={refreshAll} />
        </TabsContent>

        <TabsContent value="reality">
          <NodeRealityTab
            node={node}
            onUseTargetForInbound={(preset) => {
              setEditingInbound(null);
              setRealityPreset(preset);
              setInboundDrawerOpen(true);
            }}
          />
        </TabsContent>

        <TabsContent value="agent">
          <NodeAgentLogsTab
            node={node}
            onOpenInstallModal={() => {
              void openInstall();
            }}
            onRotateToken={() => {
              void handleRotateToken();
            }}
            onRestartXray={handleRestartXray}
            restartingXray={restartingXray}
          />
        </TabsContent>
      </Tabs>

      <NodeFormDrawer
        open={editNodeOpen}
        onOpenChange={setEditNodeOpen}
        mode="edit"
        node={node}
        onSaved={() => refreshAll()}
      />

      <NodeInstallModal
        open={installOpen}
        onOpenChange={setInstallOpen}
        nodeId={node.id}
        info={provisionInfo}
        onUpdatedInfo={(next) => {
          setProvisionInfo(next);
          refreshAll();
        }}
      />

      <NodeInboundDrawer
        open={inboundDrawerOpen}
        onOpenChange={setInboundDrawerOpen}
        nodeId={node.id}
        isLocalNode={isLocal}
        nodeAddress={node.address || ''}
        editingRow={editingInbound}
        siblingInbounds={nodeInbounds}
        realityPreset={realityPreset}
        onSaved={refreshAll}
      />

      <Modal
        open={deletingInbound != null}
        onOpenChange={(open) => {
          if (!open) setDeletingInbound(null);
        }}
        title={`删除入站「${deletingInbound?.remark || deletingInbound?.port || ''}」`}
        description="删除入站后，已挂载到该入站的用户链接将移除该节点入口。"
        footer={
          <>
            <Button variant="secondary" onClick={() => setDeletingInbound(null)}>
              取消
            </Button>
            <Button variant="danger" onClick={confirmDeleteInbound}>
              确认删除
            </Button>
          </>
        }
      >
        <p className="text-xs text-[color:var(--xmb-text-muted)]">
          节点在线时会自动下发热更新同步。
        </p>
      </Modal>
    </div>
  );
}
