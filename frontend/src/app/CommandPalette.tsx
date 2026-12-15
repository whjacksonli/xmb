import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowRight,
  Plus,
  RotateCw,
  Search,
  Server,
  User,
  Waypoints,
} from 'lucide-react';
import { keys } from '@/api/queryKeys';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import { ClientPageResponseSchema, type ClientRecord } from '@/schemas/client';
import type { Node } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { Modal } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Badge } from '@/components/ui/badge';
import { Flag, RoleBadge, StatusDot } from '@/components/xmb/NodeBadges';

const QUICK_ROUTES = [
  { path: '/', label: '总览仪表盘', desc: 'KPI、节点图概览、节点卡片与实时告警' },
  { path: '/topology', label: '节点图', desc: '中转与落地节点可视化拖线编排' },
  { path: '/nodes', label: '节点管理', desc: '新增节点、安装命令、配置同步与入站管理' },
  { path: '/forwards', label: '转发端口', desc: '全部中转端口汇总与批量操作' },
  { path: '/users', label: '用户与订阅', desc: '全局客户端、配额到期与一键复制订阅' },
  { path: '/settings', label: '系统设置', desc: '面板监听、证书、两步验证、令牌与备份' },
] as const;

interface QuickActionEntry {
  id: string;
  label: string;
  desc: string;
  keywords: string[];
  kind: 'navigate' | 'restart_xray';
  path?: string;
  node?: Node;
}

export function CommandPalette({
  open,
  onOpenChange,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data: nodes = [] } = useNodesQuery();
  const [q, setQ] = useState('');
  const [debouncedQ, setDebouncedQ] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);
  const [restartingNodeId, setRestartingNodeId] = useState<number | null>(null);

  useEffect(() => {
    if (!open) {
      setQ('');
      setDebouncedQ('');
      setActiveIndex(0);
    }
  }, [open]);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQ(q.trim());
    }, 150);
    return () => window.clearTimeout(timer);
  }, [q]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        onOpenChange(!open);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, onOpenChange]);

  const keyword = q.trim().toLowerCase();

  const clientsSearchQuery = useQuery({
    queryKey: ['clients', 'palette-search', debouncedQ],
    enabled: open,
    staleTime: 10000,
    queryFn: async (): Promise<ClientRecord[]> => {
      const msg = await HttpUtil.get(
        '/panel/api/clients/list/paged',
        {
          page: 1,
          pageSize: 8,
          search: debouncedQ || undefined,
          omitSummary: true,
        },
        { silent: true },
      );
      if (!msg?.success) return [];
      const parsed = parseMsg(msg, ClientPageResponseSchema, 'clients/list/paged');
      return parsed.obj?.items ?? [];
    },
  });

  const jump = useCallback(
    (path: string) => {
      onOpenChange(false);
      navigate(path);
    },
    [navigate, onOpenChange],
  );

  const restartNodeXray = useCallback(
    async (targetNode: Node) => {
      if (restartingNodeId != null) return;
      setRestartingNodeId(targetNode.id);
      try {
        const msg = await HttpUtil.post(`/panel/api/nodes/restartXray/${targetNode.id}`);
        if (msg?.success) {
          void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
          void queryClient.invalidateQueries({ queryKey: keys.alerts.root() });
          onOpenChange(false);
        }
      } finally {
        setRestartingNodeId(null);
      }
    },
    [onOpenChange, queryClient, restartingNodeId],
  );

  const matchedActions = useMemo<QuickActionEntry[]>(() => {
    const baseActions: QuickActionEntry[] = [
      {
        id: 'act-add-node',
        label: '新增被控节点',
        desc: '打开新增节点抽屉并生成 Agent 一键安装命令',
        keywords: ['新增节点', '添加节点', '新建节点', 'add node', 'agent'],
        kind: 'navigate',
        path: '/nodes?action=add',
      },
      {
        id: 'act-add-forward',
        label: '新增中转转发端口',
        desc: '在中转机与目标落地入站之间创建端口转发隧道',
        keywords: ['新增转发', '添加转发', '新建转发', '隧道', 'add forward', 'tunnel'],
        kind: 'navigate',
        path: '/forwards?action=add',
      },
      {
        id: 'act-add-user',
        label: '新增订阅用户',
        desc: '创建全局客户端并挂载到多节点入站',
        keywords: ['新增用户', '添加用户', '新建客户端', 'add user', 'client'],
        kind: 'navigate',
        path: '/users?action=add',
      },
    ];

    const restartableNodes = nodes.filter(
      (n) => n.enable && n.mode !== 'external' && (n.mode === 'local' || n.status === 'online'),
    );
    const restartActions: QuickActionEntry[] = restartableNodes.map((n) => ({
      id: `act-restart-${n.id}`,
      label: `重启 Xray · ${n.name}`,
      desc: `${n.publicHost || n.address || '主控本机'}（在线热重启 Xray 核心）`,
      keywords: [
        '重启',
        'restart',
        'xray',
        n.name.toLowerCase(),
        (n.publicHost || '').toLowerCase(),
        (n.countryCode || '').toLowerCase(),
      ],
      kind: 'restart_xray',
      node: n,
    }));

    if (!keyword) {
      return [...baseActions, ...restartActions.slice(0, 2)];
    }

    return [...baseActions, ...restartActions]
      .filter(
        (a) =>
          a.label.toLowerCase().includes(keyword) ||
          a.desc.toLowerCase().includes(keyword) ||
          a.keywords.some((kw) => kw.includes(keyword)),
      )
      .slice(0, 8);
  }, [nodes, keyword]);

  const matchedNodes = useMemo(
    () =>
      nodes
        .filter(
          (n) =>
            !keyword ||
            n.name.toLowerCase().includes(keyword) ||
            (n.publicHost || '').toLowerCase().includes(keyword) ||
            n.address.toLowerCase().includes(keyword) ||
            (n.countryCode || '').toLowerCase().includes(keyword) ||
            (n.provider || '').toLowerCase().includes(keyword),
        )
        .slice(0, 6),
    [nodes, keyword],
  );

  const matchedUsers = useMemo(() => {
    const raw = clientsSearchQuery.data ?? [];
    if (!keyword) {
      return raw.slice(0, 5);
    }
    return raw
      .filter(
        (u) =>
          u.email.toLowerCase().includes(keyword) ||
          (u.comment || '').toLowerCase().includes(keyword) ||
          (u.subId || '').toLowerCase().includes(keyword),
      )
      .slice(0, 6);
  }, [clientsSearchQuery.data, keyword]);

  const matchedRoutes = useMemo(
    () =>
      QUICK_ROUTES.filter(
        (r) =>
          !keyword ||
          r.label.toLowerCase().includes(keyword) ||
          r.desc.toLowerCase().includes(keyword),
      ),
    [keyword],
  );

  const selectableCommands = useMemo(() => {
    const list: Array<() => void> = [];
    for (const act of matchedActions) {
      if (act.kind === 'restart_xray' && act.node) {
        const target = act.node;
        list.push(() => {
          void restartNodeXray(target);
        });
      } else if (act.path) {
        const p = act.path;
        list.push(() => jump(p));
      }
    }
    for (const n of matchedNodes) {
      list.push(() => jump(`/nodes/${n.id}`));
    }
    for (const u of matchedUsers) {
      list.push(() => jump(`/users?search=${encodeURIComponent(u.email)}`));
    }
    for (const r of matchedRoutes) {
      list.push(() => jump(r.path));
    }
    return list;
  }, [matchedActions, matchedNodes, matchedUsers, matchedRoutes, jump, restartNodeXray]);

  useEffect(() => {
    setActiveIndex(0);
  }, [keyword]);

  const handleInputKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (selectableCommands.length === 0) return;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActiveIndex((prev) => (prev + 1) % selectableCommands.length);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActiveIndex((prev) => (prev - 1 + selectableCommands.length) % selectableCommands.length);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const fn = selectableCommands[activeIndex];
      if (fn) fn();
    }
  };

  const actionOffset = 0;
  const nodeOffset = actionOffset + matchedActions.length;
  const userOffset = nodeOffset + matchedNodes.length;
  const routeOffset = userOffset + matchedUsers.length;
  const hasAnyResult = selectableCommands.length > 0;

  return (
    <Modal open={open} onOpenChange={onOpenChange} title="全局命令面板" className="max-w-xl">
      <div className="flex flex-col gap-3">
        <div className="relative">
          <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-[color:var(--xmb-text-muted)]" />
          <Input
            autoFocus
            value={q}
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={handleInputKeyDown}
            placeholder="搜索节点、用户邮箱/备注、快捷操作（如：新增转发、重启 Xray）..."
            className="pl-9"
          />
        </div>

        <div className="max-h-96 space-y-3 overflow-y-auto">
          {!hasAnyResult ? (
            <div className="py-8 text-center text-xs text-[color:var(--xmb-text-muted)]">
              未找到匹配的节点、用户或命令
            </div>
          ) : null}

          {matchedActions.length > 0 ? (
            <div>
              <div className="mb-1 px-1 text-[11px] font-semibold text-[color:var(--xmb-text-muted)]">
                快捷操作
              </div>
              <div className="space-y-1">
                {matchedActions.map((act, idx) => {
                  const flatIdx = actionOffset + idx;
                  const isActive = activeIndex === flatIdx;
                  const isRestarting =
                    act.kind === 'restart_xray' &&
                    act.node != null &&
                    restartingNodeId === act.node.id;
                  return (
                    <button
                      key={act.id}
                      type="button"
                      disabled={isRestarting}
                      onMouseEnter={() => setActiveIndex(flatIdx)}
                      onClick={() => {
                        if (act.kind === 'restart_xray' && act.node) {
                          void restartNodeXray(act.node);
                        } else if (act.path) {
                          jump(act.path);
                        }
                      }}
                      className={`flex w-full items-center justify-between rounded-lg px-2.5 py-2 text-left text-sm cursor-pointer transition-colors ${
                        isActive
                          ? 'bg-[color:var(--xmb-card-inner)]'
                          : 'hover:bg-[color:var(--xmb-card-inner)]'
                      }`}
                    >
                      <div className="flex items-center gap-2.5 min-w-0">
                        {act.kind === 'restart_xray' ? (
                          <RotateCw
                            className={`h-4 w-4 shrink-0 text-[color:var(--xmb-forward)] ${
                              isRestarting ? 'animate-spin' : ''
                            }`}
                          />
                        ) : act.id === 'act-add-forward' ? (
                          <Waypoints className="h-4 w-4 shrink-0 text-[color:var(--xmb-forward)]" />
                        ) : (
                          <Plus className="h-4 w-4 shrink-0 text-[color:var(--xmb-inbound)]" />
                        )}
                        <div className="min-w-0">
                          <div className="truncate font-medium text-[color:var(--xmb-text)]">
                            {act.label}
                          </div>
                          <div className="truncate text-xs text-[color:var(--xmb-text-muted)]">
                            {act.desc}
                          </div>
                        </div>
                      </div>
                      <Badge tone={act.kind === 'restart_xray' ? 'amber' : 'primary'}>
                        {act.kind === 'restart_xray' ? (isRestarting ? '重启中…' : '执行') : '打开'}
                      </Badge>
                    </button>
                  );
                })}
              </div>
            </div>
          ) : null}

          {matchedNodes.length > 0 ? (
            <div>
              <div className="mb-1 px-1 text-[11px] font-semibold text-[color:var(--xmb-text-muted)]">
                节点直达
              </div>
              <div className="space-y-1">
                {matchedNodes.map((n, idx) => {
                  const flatIdx = nodeOffset + idx;
                  const isActive = activeIndex === flatIdx;
                  const canRestart = n.enable && (n.mode === 'local' || n.status === 'online');
                  const isRestarting = restartingNodeId === n.id;
                  return (
                    <div
                      key={n.id}
                      onMouseEnter={() => setActiveIndex(flatIdx)}
                      className={`flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-sm transition-colors ${
                        isActive
                          ? 'bg-[color:var(--xmb-card-inner)]'
                          : 'hover:bg-[color:var(--xmb-card-inner)]'
                      }`}
                    >
                      <button
                        type="button"
                        onClick={() => jump(`/nodes/${n.id}`)}
                        className="flex flex-1 min-w-0 items-center gap-2 text-left cursor-pointer"
                      >
                        <StatusDot status={n.status} enable={n.enable && !n.quotaExceeded} />
                        <Flag code={n.countryCode} />
                        <span className="truncate font-medium text-[color:var(--xmb-text)]">
                          {n.name}
                        </span>
                        <RoleBadge role={n.role} isLocal={n.mode === 'local'} />
                        {n.quotaExceeded ? <Badge tone="red">超额停用</Badge> : null}
                      </button>
                      <div className="flex shrink-0 items-center gap-2">
                        <span className="hidden sm:inline-flex items-center gap-1 text-xs text-[color:var(--xmb-text-muted)] tabular-nums">
                          <Server className="h-3 w-3" />
                          {n.publicHost || n.address || '本机'}
                        </span>
                        {canRestart ? (
                          <button
                            type="button"
                            title={`重启 ${n.name} 的 Xray`}
                            disabled={isRestarting}
                            onClick={(e) => {
                              e.stopPropagation();
                              void restartNodeXray(n);
                            }}
                            className="inline-flex items-center gap-1 rounded-md border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] px-2 py-0.5 text-[11px] font-medium text-[color:var(--xmb-text)] hover:brightness-98 cursor-pointer"
                          >
                            <RotateCw
                              className={`h-3 w-3 ${isRestarting ? 'animate-spin' : ''}`}
                            />
                            重启 Xray
                          </button>
                        ) : null}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          ) : null}

          {matchedUsers.length > 0 ? (
            <div>
              <div className="mb-1 px-1 text-[11px] font-semibold text-[color:var(--xmb-text-muted)]">
                用户与订阅
              </div>
              <div className="space-y-1">
                {matchedUsers.map((u, idx) => {
                  const flatIdx = userOffset + idx;
                  const isActive = activeIndex === flatIdx;
                  return (
                    <button
                      key={u.email}
                      type="button"
                      onMouseEnter={() => setActiveIndex(flatIdx)}
                      onClick={() => jump(`/users?search=${encodeURIComponent(u.email)}`)}
                      className={`flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-2 text-left text-sm cursor-pointer transition-colors ${
                        isActive
                          ? 'bg-[color:var(--xmb-card-inner)]'
                          : 'hover:bg-[color:var(--xmb-card-inner)]'
                      }`}
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <User className="h-3.5 w-3.5 shrink-0 text-[color:var(--xmb-user)]" />
                        <span className="truncate font-medium text-[color:var(--xmb-text)]">
                          {u.email}
                        </span>
                        {u.comment ? (
                          <span className="truncate text-xs text-[color:var(--xmb-text-muted)]">
                            · {u.comment}
                          </span>
                        ) : null}
                      </div>
                      <div className="flex shrink-0 items-center gap-1.5">
                        <Badge tone={u.enable === false ? 'neutral' : 'green'}>
                          {u.enable === false ? '已停用' : `${(u.inboundIds ?? []).length} 入站`}
                        </Badge>
                        <ArrowRight className="h-3.5 w-3.5 text-[color:var(--xmb-text-muted)]" />
                      </div>
                    </button>
                  );
                })}
              </div>
            </div>
          ) : null}

          {matchedRoutes.length > 0 ? (
            <div>
              <div className="mb-1 px-1 text-[11px] font-semibold text-[color:var(--xmb-text-muted)]">
                页面导航
              </div>
              <div className="space-y-1">
                {matchedRoutes.map((r, idx) => {
                  const flatIdx = routeOffset + idx;
                  const isActive = activeIndex === flatIdx;
                  return (
                    <button
                      key={r.path}
                      type="button"
                      onMouseEnter={() => setActiveIndex(flatIdx)}
                      onClick={() => jump(r.path)}
                      className={`flex w-full items-center justify-between rounded-lg px-2.5 py-2 text-left text-sm cursor-pointer transition-colors ${
                        isActive
                          ? 'bg-[color:var(--xmb-card-inner)]'
                          : 'hover:bg-[color:var(--xmb-card-inner)]'
                      }`}
                    >
                      <div>
                        <div className="font-medium text-[color:var(--xmb-text)]">{r.label}</div>
                        <div className="text-xs text-[color:var(--xmb-text-muted)]">{r.desc}</div>
                      </div>
                      <ArrowRight className="h-3.5 w-3.5 text-[color:var(--xmb-text-muted)]" />
                    </button>
                  );
                })}
              </div>
            </div>
          ) : null}
        </div>
      </div>
    </Modal>
  );
}
