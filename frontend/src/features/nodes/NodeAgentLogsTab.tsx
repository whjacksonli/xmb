import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowUpCircle, KeyRound, Link2, RefreshCw, RotateCw, Terminal } from 'lucide-react';
import { keys } from '@/api/queryKeys';
import type { Node, NodeTailLogResult } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { GlassCard, InnerTile } from '@/components/xmb/GlassCard';

export function normalizeXrayVersion(version: string | undefined | null): string {
  return (version ?? '').trim().replace(/^v/i, '');
}

export function isSameXrayVersion(
  a: string | undefined | null,
  b: string | undefined | null,
): boolean {
  const left = normalizeXrayVersion(a);
  const right = normalizeXrayVersion(b);
  return left !== '' && right !== '' && left === right;
}

export interface NodeAgentLogsTabProps {
  node: Node;
  onOpenInstallModal: () => void;
  onRotateToken: () => void;
  onRestartXray: () => Promise<void>;
  restartingXray: boolean;
}

export function NodeAgentLogsTab({
  node,
  onOpenInstallModal,
  onRotateToken,
  onRestartXray,
  restartingXray,
}: NodeAgentLogsTabProps) {
  const queryClient = useQueryClient();
  const isLocal = node.mode === 'local';

  const [logKind, setLogKind] = useState<'all' | 'access' | 'error'>('all');
  const [lineLimit, setLineLimit] = useState('100');
  const [keyword, setKeyword] = useState('');
  const [autoRefresh, setAutoRefresh] = useState(false);

  const [selectedVersion, setSelectedVersion] = useState('');
  const [upgrading, setUpgrading] = useState(false);
  const [upgradingAgent, setUpgradingAgent] = useState(false);
  const [syncingEndpoints, setSyncingEndpoints] = useState(false);

  const agentLatest = node.agentLatestVersion ?? '';
  const agentOutdated =
    !isLocal && agentLatest !== '' && (node.agentVersion ?? '') !== agentLatest;
  const agentUpgradeBusy =
    node.agentUpgradeState === 'upgrading' ||
    node.agentUpgradeState === 'restarting' ||
    node.agentUpgradeState === 'verifying';

  const handleUpgradeAgent = async () => {
    setUpgradingAgent(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/upgradeAgent/${node.id}`);
      if (msg.success) {
        void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
      }
    } finally {
      setUpgradingAgent(false);
    }
  };

  const handleUpdateMasterEndpoints = async () => {
    setSyncingEndpoints(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/updateMasterEndpoints/${node.id}`);
      if (msg.success) {
        void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
      }
    } finally {
      setSyncingEndpoints(false);
    }
  };

  const versionsQuery = useQuery({
    queryKey: ['nodes', 'xrayVersions'],
    queryFn: async (): Promise<string[]> => {
      const msg = await HttpUtil.get<string[]>('/panel/api/nodes/xrayVersions', undefined, {
        silent: true,
      });
      if (!msg.success || !Array.isArray(msg.obj)) return [];
      return msg.obj;
    },
    staleTime: 60000,
  });

  const logsQuery = useQuery({
    queryKey: ['nodes', 'logs', node.id, logKind, lineLimit],
    queryFn: async (): Promise<NodeTailLogResult> => {
      const msg = await HttpUtil.get<NodeTailLogResult>(
        `/panel/api/nodes/logs/${node.id}`,
        { kind: logKind, lines: Number(lineLimit) || 100 },
        { silent: true },
      );
      if (!msg.success || !msg.obj) {
        return { lines: [], offline: false };
      }
      return msg.obj;
    },
    refetchInterval: autoRefresh ? 5000 : false,
  });

  const filteredLines = useMemo(() => {
    const raw = logsQuery.data?.lines ?? [];
    const kw = keyword.trim().toLowerCase();
    if (!kw) return raw;
    return raw.filter((line) => line.toLowerCase().includes(kw));
  }, [logsQuery.data?.lines, keyword]);

  const latestXrayVersion = versionsQuery.data?.[0] ?? '';
  const effectiveTargetVersion = selectedVersion || latestXrayVersion;
  const isLatestXrayVersion = isSameXrayVersion(node.xrayVersion, latestXrayVersion);
  const isSameTargetVersion = isSameXrayVersion(node.xrayVersion, effectiveTargetVersion);

  const handleUpgradeXray = async () => {
    if (upgrading || !effectiveTargetVersion || isSameTargetVersion) return;
    setUpgrading(true);
    try {
      const msg = await HttpUtil.post(`/panel/api/nodes/installXray/${node.id}`, {
        version: effectiveTargetVersion,
      });
      if (msg.success) {
        void queryClient.invalidateQueries({ queryKey: keys.nodes.root() });
        void logsQuery.refetch();
      }
    } finally {
      setUpgrading(false);
    }
  };

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <GlassCard className="space-y-3 p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
              Agent 与守护进程状态
            </h3>
            <div className="flex items-center gap-1.5">
              {!isLocal && node.status === 'online' ? (
                <Badge tone={node.agentE2e ? 'green' : 'amber'}>
                  {node.agentE2e ? 'Ed25519 + X25519 加密' : '旧版明文帧'}
                </Badge>
              ) : null}
              <Badge tone={node.status === 'online' || isLocal ? 'green' : 'amber'}>
                {isLocal ? '主控内置运行时' : node.status === 'online' ? 'WSS 在线' : '离线'}
              </Badge>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2.5 text-xs">
            <InnerTile>
              <div className="text-[color:var(--xmb-text-muted)]">Agent 版本</div>
              <div className="mt-1 font-mono font-medium text-[color:var(--xmb-text)]">
                {isLocal ? 'Local Runtime (v2)' : node.agentVersion || '—'}
                {agentOutdated ? (
                  <span className="ml-1.5 align-middle">
                    <Badge tone="amber">待升级 → {agentLatest}</Badge>
                  </span>
                ) : null}
              </div>
            </InnerTile>
            <InnerTile>
              <div className="text-[color:var(--xmb-text-muted)]">配置修订号</div>
              <div className="mt-1 font-mono font-medium tabular-nums text-[color:var(--xmb-text)]">
                rev {node.appliedRev} / {node.configRev}
              </div>
            </InnerTile>
            <InnerTile>
              <div className="text-[color:var(--xmb-text-muted)]">操作系统</div>
              <div className="mt-1 truncate text-[color:var(--xmb-text)]">
                {node.os || (isLocal ? '主控宿主机' : '未上报')}
              </div>
            </InnerTile>
            <InnerTile>
              <div className="text-[color:var(--xmb-text-muted)]">令牌前缀</div>
              <div className="mt-1 font-mono text-[color:var(--xmb-text)]">
                {isLocal ? '无需令牌' : node.agentTokenPrefix || '已签发'}
              </div>
            </InnerTile>
            {!isLocal ? (
              <InnerTile className="col-span-2">
                <div className="text-[color:var(--xmb-text-muted)]">当前接入地址</div>
                <div className="mt-1 break-all font-mono text-[color:var(--xmb-text)]">
                  {node.activeMasterUrl || '未上报（需新版 Agent）'}
                </div>
              </InnerTile>
            ) : null}
          </div>

          <div className="flex flex-wrap items-center gap-2 pt-1">
            <Button
              variant="secondary"
              size="sm"
              disabled={restartingXray}
              onClick={() => {
                void onRestartXray();
              }}
            >
              <RotateCw className={`h-3.5 w-3.5 ${restartingXray ? 'animate-spin' : ''}`} />
              {restartingXray ? '重启中…' : '重启节点 Xray'}
            </Button>

            {!isLocal ? (
              <>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={upgradingAgent || agentUpgradeBusy || node.status !== 'online'}
                  onClick={() => {
                    void handleUpgradeAgent();
                  }}
                >
                  <ArrowUpCircle className={`h-3.5 w-3.5 ${upgradingAgent || agentUpgradeBusy ? 'animate-pulse' : ''}`} />
                  {upgradingAgent || agentUpgradeBusy ? 'Agent 升级中…' : '升级 Agent'}
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={syncingEndpoints || node.status !== 'online'}
                  onClick={() => {
                    void handleUpdateMasterEndpoints();
                  }}
                >
                  <Link2 className="h-3.5 w-3.5" />
                  {syncingEndpoints ? '下发地址中…' : '同步接入地址'}
                </Button>
                <Button variant="secondary" size="sm" onClick={onOpenInstallModal}>
                  <Terminal className="h-3.5 w-3.5" />
                  查看重装命令
                </Button>
                <Button variant="secondary" size="sm" onClick={onRotateToken}>
                  <KeyRound className="h-3.5 w-3.5" />
                  重新生成令牌
                </Button>
              </>
            ) : null}
          </div>
          {!isLocal && node.agentUpgradeState ? (
            <AgentUpgradeStatus
              state={node.agentUpgradeState}
              target={node.agentUpgradeTarget ?? ''}
              error={node.agentUpgradeError ?? ''}
            />
          ) : null}
          {!isLocal && node.endpointSyncState ? (
            <InnerTile className="space-y-1 text-xs">
              <div className="flex items-center gap-2">
                <span className="text-[color:var(--xmb-text-muted)]">接入地址切换</span>
                <Badge
                  tone={
                    node.endpointSyncState === 'unsupported' ||
                    node.endpointSyncState === 'upgrade_required'
                      ? 'amber'
                      : 'red'
                  }
                >
                  {node.endpointSyncState === 'unsupported'
                    ? '需重装'
                    : node.endpointSyncState === 'upgrade_required'
                      ? '需先升级 Agent'
                      : '切换失败'}
                </Badge>
              </div>
              {node.endpointSyncError ? (
                <div className="break-all text-[color:var(--xmb-danger)]">
                  {node.endpointSyncError}
                </div>
              ) : null}
            </InnerTile>
          ) : null}
        </GlassCard>

        <GlassCard className="space-y-3 p-4">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
              Xray-core 版本管理与升级
            </h3>
            <div className="flex items-center gap-1.5">
              {isLatestXrayVersion ? <Badge tone="green">已是最新版本</Badge> : null}
              <span className="font-mono text-xs text-[color:var(--xmb-text-muted)]">
                当前：{node.xrayVersion || '未知'}
              </span>
            </div>
          </div>

          <p className="text-xs text-[color:var(--xmb-text-muted)]">
            从官方 XTLS/Xray-core Release 拉取安装包，校验 SHA-256 摘要并通过配置预检后平滑替换此节点的 Xray 二进制。
          </p>

          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
            <label className="block space-y-1 sm:col-span-2">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">目标版本</span>
              <NativeSelect
                value={effectiveTargetVersion}
                onChange={(e) => setSelectedVersion(e.target.value)}
              >
                {(versionsQuery.data ?? []).length === 0 ? (
                  <option value="">正在加载官方版本列表…</option>
                ) : (
                  (versionsQuery.data ?? []).map((v) => (
                    <option key={v} value={v}>
                      {v}
                    </option>
                  ))
                )}
              </NativeSelect>
            </label>

            <div className="flex items-end">
              <Button
                className="w-full"
                disabled={upgrading || !effectiveTargetVersion || isSameTargetVersion}
                onClick={() => {
                  void handleUpgradeXray();
                }}
              >
                <ArrowUpCircle className="h-4 w-4" />
                {upgrading ? '升级中…' : '切换 / 升级'}
              </Button>
            </div>
          </div>

          {isSameTargetVersion && !isLatestXrayVersion ? (
            <p className="text-xs text-[color:var(--xmb-text-muted)]">
              当前节点已运行所选版本。
            </p>
          ) : null}

          {node.xrayError ? (
            <InnerTile className="border border-[color:var(--xmb-danger)]/40 text-xs text-[color:var(--xmb-danger)]">
              最近核心错误：{node.xrayError}
            </InnerTile>
          ) : null}
        </GlassCard>
      </div>

      <GlassCard className="space-y-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <div className="flex items-center rounded-full bg-[color:var(--xmb-card-inner)] p-1">
              {(
                [
                  ['all', '全部日志'],
                  ['access', '访问日志 (Access)'],
                  ['error', '运行与错误 (Error)'],
                ] as const
              ).map(([val, label]) => (
                <button
                  key={val}
                  type="button"
                  onClick={() => setLogKind(val)}
                  className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                    logKind === val
                      ? 'bg-[color:var(--xmb-inbound)] text-white'
                      : 'text-[color:var(--xmb-text-muted)]'
                  }`}
                >
                  {label}
                </button>
              ))}
            </div>

            <label className="flex items-center gap-1.5 text-xs text-[color:var(--xmb-text-muted)]">
              <span>行数</span>
              <NativeSelect
                value={lineLimit}
                onChange={(e) => setLineLimit(e.target.value)}
                className="h-8 w-24 text-xs"
              >
                <option value="50">50 行</option>
                <option value="100">100 行</option>
                <option value="200">200 行</option>
                <option value="500">500 行</option>
              </NativeSelect>
            </label>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Input
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
              placeholder="过滤关键词 / 邮箱 / 域名…"
              aria-label="过滤日志关键词"
              className="h-8 w-48 text-xs"
            />
            <div className="flex items-center gap-1.5 text-xs text-[color:var(--xmb-text-muted)]">
              <Switch
                checked={autoRefresh}
                onCheckedChange={setAutoRefresh}
                aria-label="自动刷新日志"
              />
              <span>实时追尾</span>
            </div>
            <Button
              variant="secondary"
              size="sm"
              disabled={logsQuery.isFetching}
              onClick={() => {
                void logsQuery.refetch();
              }}
            >
              <RefreshCw className={`h-3.5 w-3.5 ${logsQuery.isFetching ? 'animate-spin' : ''}`} />
              刷新
            </Button>
          </div>
        </div>

        <div className="max-h-[420px] min-h-[220px] overflow-auto rounded-[10px] bg-slate-950 p-3.5 font-mono text-xs leading-relaxed text-slate-200">
          {logsQuery.data?.offline ? (
            <div className="py-10 text-center text-amber-300">
              节点当前离线，待 xmb-agent 重新建立 WSS 连接后即可实时拉取日志。
            </div>
          ) : filteredLines.length === 0 ? (
            <div className="py-10 text-center text-slate-400">
              暂无匹配的日志记录
            </div>
          ) : (
            filteredLines.map((line, i) => (
              <div key={`${i}-${line.slice(0, 24)}`} className="whitespace-pre-wrap break-all py-0.5">
                {line}
              </div>
            ))
          )}
        </div>
      </GlassCard>
    </div>
  );
}

const AGENT_UPGRADE_STATE_LABEL: Record<string, { label: string; tone: 'amber' | 'red' | 'primary' }> = {
  upgrading: { label: '正在下载并校验新版本', tone: 'primary' },
  restarting: { label: '已替换二进制，等待 Agent 重启重连', tone: 'primary' },
  verifying: { label: '新版本已重连，正在 20 秒稳定确认', tone: 'primary' },
  failed: { label: '升级失败', tone: 'red' },
  unsupported: { label: '需手动重装', tone: 'amber' },
};

function AgentUpgradeStatus({
  state,
  target,
  error,
}: {
  state: string;
  target: string;
  error: string;
}) {
  const meta = AGENT_UPGRADE_STATE_LABEL[state] ?? { label: state, tone: 'amber' as const };
  return (
    <InnerTile className="space-y-1 text-xs">
      <div className="flex items-center gap-2">
        <span className="text-[color:var(--xmb-text-muted)]">Agent 升级</span>
        <Badge tone={meta.tone}>{meta.label}</Badge>
        {target ? (
          <span className="font-mono text-[color:var(--xmb-text-muted)]">目标 {target}</span>
        ) : null}
      </div>
      {error ? <div className="break-all text-[color:var(--xmb-danger)]">{error}</div> : null}
    </InnerTile>
  );
}
