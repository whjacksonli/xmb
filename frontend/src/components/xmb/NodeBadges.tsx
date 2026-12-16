import { Badge, type BadgeTone } from '@/components/ui/badge';
import { cn } from '@/components/ui/utils';
import type { Forward, Node } from '@/generated/zod';

export function StatusDot({
  status,
  enable = true,
  className,
}: {
  status?: string;
  enable?: boolean;
  className?: string;
}) {
  if (!enable) {
    return (
      <span
        title="已停用"
        className={cn('inline-block h-2.5 w-2.5 shrink-0 rounded-full bg-[color:var(--xmb-text-muted)]/45', className)}
      />
    );
  }
  if (status === 'manual') {
    return (
      <span
        title="手动前置机（无受控端）"
        className={cn(
          'inline-block h-2.5 w-2.5 shrink-0 rounded-full border-2 border-[color:var(--xmb-forward)] bg-transparent',
          className,
        )}
      />
    );
  }
  if (status === 'online') {
    return (
      <span
        title="在线"
        className={cn('relative inline-flex h-2.5 w-2.5 shrink-0', className)}
      >
        <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-[color:var(--xmb-online)] opacity-45" />
        <span className="relative inline-flex h-2.5 w-2.5 rounded-full bg-[color:var(--xmb-online)]" />
      </span>
    );
  }
  if (status === 'upgrade_required') {
    return (
      <span
        title="Agent 需要升级"
        className={cn('inline-block h-2.5 w-2.5 shrink-0 rounded-full bg-[color:var(--xmb-warn)]', className)}
      />
    );
  }
  return (
    <span
      title="离线"
      className={cn('inline-block h-2.5 w-2.5 shrink-0 rounded-full bg-[color:var(--xmb-danger)]', className)}
    />
  );
}

export function RoleBadge({
  isLocal,
  isExternal,
}: {
  role?: string;
  isLocal?: boolean;
  isExternal?: boolean;
}) {
  if (isLocal) {
    return <Badge tone="purple">主控</Badge>;
  }
  if (isExternal) {
    return <Badge tone="amber">前置机</Badge>;
  }
  return null;
}

export function Flag({ code, className }: { code?: string; className?: string }) {
  const clean = (code || '').trim().toLowerCase();
  if (!/^[a-z]{2}$/.test(clean)) {
    return (
      <span
        className={cn(
          'inline-flex h-4 min-w-5 items-center justify-center rounded-[4px] bg-[color:var(--xmb-card-inner)] px-1 text-[10px] font-semibold uppercase text-[color:var(--xmb-text-muted)]',
          className,
        )}
      >
        --
      </span>
    );
  }
  return (
    <span
      title={clean.toUpperCase()}
      className={cn(`fi fi-${clean} shrink-0 rounded-[3px] text-sm`, className)}
    />
  );
}

export function ProtoTag({ protocol, network, security }: { protocol: string; network?: string; security?: string }) {
  const p = protocol.toUpperCase();
  let tone: BadgeTone = 'primary';
  if (protocol === 'trojan' || protocol === 'hysteria') tone = 'amber';
  if (protocol === 'shadowsocks') tone = 'purple';
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      <Badge tone={tone}>{p}</Badge>
      {network ? <Badge tone="neutral">{network.toUpperCase()}</Badge> : null}
      {security && security !== 'none' ? <Badge tone="green">{security.toUpperCase()}</Badge> : null}
    </span>
  );
}

export function nodeSyncBadge(node: Node): { label: string; tone: BadgeTone } {
  if (node.mode === 'external') {
    return { label: '手动前置', tone: 'neutral' };
  }
  if (node.quotaExceeded) {
    return { label: '超额停用', tone: 'red' };
  }
  if (node.mode === 'local') {
    return { label: '本机直管', tone: 'purple' };
  }
  if (node.status === 'upgrade_required') {
    return { label: 'Agent 需升级', tone: 'amber' };
  }
  if (
    node.agentUpgradeState === 'upgrading' ||
    node.agentUpgradeState === 'restarting' ||
    node.agentUpgradeState === 'verifying'
  ) {
    return { label: 'Agent 升级中', tone: 'primary' };
  }
  if (node.agentUpgradeState === 'unsupported') {
    return { label: 'Agent 需重装', tone: 'amber' };
  }
  if (node.agentUpgradeState === 'failed') {
    return { label: 'Agent 升级失败', tone: 'red' };
  }
  if (node.agentLatestVersion && node.agentVersion && node.agentVersion !== node.agentLatestVersion) {
    return { label: 'Agent 待升级', tone: 'amber' };
  }
  if (node.lastError) {
    return { label: '同步异常', tone: 'red' };
  }
  if (node.configDirty || (node.configRev > 0 && node.appliedRev !== node.configRev)) {
    return { label: '待同步', tone: 'amber' };
  }
  return { label: '已同步', tone: 'green' };
}

export function nodeTrafficUsed(node: Node): number {
  const mode = (node.quotaMode || 'both').toLowerCase();
  const hasPeriodTracking =
    (node.periodStart || 0) > 0 || node.periodUp > 0 || node.periodDown > 0;
  const up = hasPeriodTracking ? node.periodUp : node.inboundUp || 0;
  const down = hasPeriodTracking ? node.periodDown : node.inboundDown || 0;
  if (mode === 'up' || mode === 'out') return up;
  if (mode === 'down') return down;
  if (mode === 'max') return Math.max(up, down);
  return up + down;
}

export function forwardStatusBadge(fwd: Forward): { label: string; tone: BadgeTone } {
  if (!fwd.enable) {
    return { label: '已停用', tone: 'neutral' };
  }
  if (fwd.autoDisabled) {
    const now = Date.now();
    if (fwd.expiryTime > 0 && fwd.expiryTime <= now) {
      return { label: '到期停用', tone: 'red' };
    }
    return { label: '超额停用', tone: 'red' };
  }
  if (fwd.upstreamBrokenReason) {
    if (
      fwd.upstreamBrokenReason.includes('删除') ||
      fwd.upstreamBrokenReason.includes('环路')
    ) {
      return { label: '链路中断', tone: 'red' };
    }
    return { label: '下游停用', tone: 'amber' };
  }
  if (fwd.consecutiveFails >= 3) {
    return { label: '探测异常', tone: 'amber' };
  }
  return { label: '转发中', tone: 'green' };
}

export function forwardLatencyBadge(fwd: Forward): { label: string; tone: BadgeTone } {
  if (fwd.relayNodeMode === 'external') {
    return { label: '不探测', tone: 'neutral' };
  }
  const samples = fwd.probeSamples || [];
  if (!fwd.enable || fwd.autoDisabled) {
    return { label: '—', tone: 'neutral' };
  }
  if (samples.length === 0) {
    return { label: '待探测', tone: 'neutral' };
  }
  if (fwd.consecutiveFails > 0 || fwd.latencyMs <= 0) {
    return { label: fwd.lossPct > 0 ? `丢包 ${fwd.lossPct}%` : '超时', tone: 'red' };
  }
  if (fwd.latencyMs < 50) {
    return { label: `${fwd.latencyMs} ms`, tone: 'green' };
  }
  if (fwd.latencyMs <= 120) {
    return { label: `${fwd.latencyMs} ms`, tone: 'amber' };
  }
  return { label: `${fwd.latencyMs} ms`, tone: 'red' };
}
