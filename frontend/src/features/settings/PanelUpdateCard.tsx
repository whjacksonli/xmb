import { useCallback, useEffect, useRef, useState } from 'react';
import { ArrowUpCircle, Copy, RefreshCw, ShieldAlert } from 'lucide-react';
import {
  PanelUpdateInfoSchema,
  PanelUpdateStatusSchema,
  type PanelUpdateInfo,
  type PanelUpdateStatus,
} from '@/generated/zod';
import { formatPanelVersion } from '@/lib/panel-version';
import { getPanelVersion } from '@/lib/runtime-globals';
import { ClipboardManager, HttpUtil, IntlUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { Badge, type BadgeTone } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { GlassCard, InnerTile } from '@/components/xmb/GlassCard';

const UPDATE_PHASE_LABEL: Record<string, string> = {
  init: '初始化',
  starting: '正在启动升级任务',
  lock: '获取升级互斥锁',
  preflight: '环境与磁盘空间预检',
  download: '下载并校验更新包',
  stop: '停止主控服务',
  backup: '一致备份程序与数据库',
  install: '安装新版本程序文件',
  migrate: '执行数据库迁移',
  start: '启动新版主控服务',
  healthcheck: '执行有界健康检查',
  rollback: '执行安全回滚恢复',
  done: '升级完成',
};

const ROLLBACK_META: Record<string, { label: string; tone: BadgeTone }> = {
  restored: { label: '已安全回滚旧版', tone: 'amber' },
  manual_required: { label: '需按备份手动恢复', tone: 'red' },
  failed: { label: '自动回滚失败', tone: 'red' },
  not_needed: { label: '原安装未改动', tone: 'neutral' },
};

const STATE_META: Record<string, { label: string; tone: BadgeTone }> = {
  pending: { label: '升级进行中', tone: 'primary' },
  success: { label: '升级成功', tone: 'green' },
  failed: { label: '升级失败', tone: 'red' },
};

export function PanelUpdateCard() {
  const [info, setInfo] = useState<PanelUpdateInfo | null>(null);
  const [checking, setChecking] = useState(false);
  const [starting, setStarting] = useState(false);
  const [status, setStatus] = useState<PanelUpdateStatus | null>(null);
  const [activeRunId, setActiveRunId] = useState<string>('');
  const [pollError, setPollError] = useState(false);
  const mountedRef = useRef(true);

  const loadUpdateInfo = useCallback(async (silent = true) => {
    setChecking(true);
    try {
      const msg = await HttpUtil.get('/panel/api/server/getPanelUpdateInfo', undefined, { silent });
      if (!mountedRef.current) return;
      if (msg?.success) {
        const parsed = PanelUpdateInfoSchema.safeParse(msg.obj);
        if (parsed.success) {
          setInfo(parsed.data);
        }
      }
    } finally {
      if (mountedRef.current) setChecking(false);
    }
  }, []);

  const loadUpdateStatus = useCallback(async () => {
    try {
      const msg = await HttpUtil.get('/panel/api/server/getUpdateStatus', undefined, {
        silent: true,
      });
      if (!mountedRef.current) return;
      if (!msg?.success) {
        setPollError(true);
        return;
      }
      const parsed = PanelUpdateStatusSchema.safeParse(msg.obj);
      if (!parsed.success) return;
      setPollError(false);
      const next = parsed.data;
      setStatus(next);
      if (activeRunId && next.runId === activeRunId && next.state !== 'pending') {
        setActiveRunId('');
        if (next.state === 'success') {
          void loadUpdateInfo(true);
        }
      }
    } catch {
      if (mountedRef.current) setPollError(true);
    }
  }, [activeRunId, loadUpdateInfo]);

  useEffect(() => {
    mountedRef.current = true;
    void loadUpdateInfo(true);
    void loadUpdateStatus();
    return () => {
      mountedRef.current = false;
    };
  }, [loadUpdateInfo, loadUpdateStatus]);

  const shouldPoll =
    activeRunId !== '' ||
    (status != null && status.state === 'pending' && status.runId !== '' && status.runId !== '0');

  useEffect(() => {
    if (!shouldPoll) return;
    const timer = window.setInterval(() => {
      void loadUpdateStatus();
    }, 3000);
    return () => window.clearInterval(timer);
  }, [shouldPoll, loadUpdateStatus]);

  const handleStartUpdate = async () => {
    setStarting(true);
    try {
      const msg = await HttpUtil.post<{ runId?: unknown }>('/panel/api/server/updatePanel');
      if (!mountedRef.current) return;
      if (msg?.success) {
        const rawRunId = msg.obj?.runId;
        const runIdStr = typeof rawRunId === 'string' ? rawRunId : '';
        if (runIdStr) {
          setActiveRunId(runIdStr);
          setStatus({
            runId: runIdStr,
            state: 'pending',
            exitCode: 0,
            finishedAt: 0,
            phase: 'starting',
            targetVersion: info?.latestVersion || '',
          });
        }
        void loadUpdateStatus();
      }
    } finally {
      if (mountedRef.current) setStarting(false);
    }
  };

  const currentVersion = info?.currentVersion || getPanelVersion();
  const hasVisibleStatus =
    status != null &&
    (status.runId !== '' ||
      status.state !== 'pending' ||
      Boolean(status.phase) ||
      Boolean(status.reason) ||
      Boolean(status.rollbackState) ||
      Boolean(status.backupPath));

  const stateMeta = STATE_META[status?.state ?? 'pending'] ?? STATE_META.pending;
  const phaseLabel = status?.phase ? (UPDATE_PHASE_LABEL[status.phase] ?? status.phase) : '';
  const rollbackMeta = status?.rollbackState ? ROLLBACK_META[status.rollbackState] : undefined;
  const busy = starting || shouldPoll;

  return (
    <GlassCard className="space-y-3 sm:col-span-2">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex flex-wrap items-center gap-2 text-sm font-semibold text-[color:var(--xmb-text)]">
            <span>主控版本与在线升级</span>
            {currentVersion ? (
              <Badge tone="neutral">{formatPanelVersion(currentVersion)}</Badge>
            ) : null}
            {info?.channel ? (
              <Badge tone={info.channel === 'dev' ? 'amber' : 'primary'}>
                {info.channel === 'dev' ? '开发通道' : '稳定通道'}
              </Badge>
            ) : null}
            {info?.updateAvailable ? (
              <Badge tone="green">发现新版本 {formatPanelVersion(info.latestVersion)}</Badge>
            ) : info ? (
              <Badge tone="neutral">已是最新</Badge>
            ) : null}
          </div>
          <p className="mt-0.5 text-xs text-[color:var(--xmb-text-muted)]">
            升级由 update.sh 执行：加互斥锁与空间预检，停服后在清理目录外一致备份程序与数据库，并执行健康检查与兼容安全回滚（数据库迁移失败时保持停服不覆盖数据库）。
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            disabled={checking}
            onClick={() => {
              void loadUpdateInfo(false);
              void loadUpdateStatus();
            }}
          >
            <RefreshCw className={`h-3.5 w-3.5 ${checking ? 'animate-spin' : ''}`} />
            {checking ? '检查中…' : '检查更新'}
          </Button>
          <Button
            size="sm"
            disabled={busy}
            onClick={() => {
              void handleStartUpdate();
            }}
          >
            <ArrowUpCircle className={`h-3.5 w-3.5 ${busy ? 'animate-pulse' : ''}`} />
            {busy ? '升级执行中…' : '立即升级主控'}
          </Button>
        </div>
      </div>

      {pollError && shouldPoll ? (
        <InnerTile className="text-xs text-[color:var(--xmb-warn)]">
          主控服务可能正在重启中，正在持续重连查询升级结果…
        </InnerTile>
      ) : null}

      {hasVisibleStatus && status ? (
        <InnerTile className="space-y-2 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-[color:var(--xmb-text)]">最近升级状态</span>
              <Badge tone={stateMeta.tone}>{stateMeta.label}</Badge>
              {phaseLabel ? <Badge tone="neutral">阶段：{phaseLabel}</Badge> : null}
              {rollbackMeta ? (
                <Badge tone={rollbackMeta.tone}>{rollbackMeta.label}</Badge>
              ) : null}
              {status.targetVersion ? (
                <span className="font-mono text-[color:var(--xmb-text-muted)]">
                  目标 {status.targetVersion}
                </span>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-[color:var(--xmb-text-muted)] tabular-nums">
              {status.runId && status.runId !== '0' ? <span>runId: {status.runId}</span> : null}
              {status.finishedAt > 0 ? (
                <span>完成于 {IntlUtil.formatDate(status.finishedAt * 1000)}</span>
              ) : status.updatedAt && status.updatedAt > 0 ? (
                <span>更新于 {IntlUtil.formatDate(status.updatedAt * 1000)}</span>
              ) : null}
            </div>
          </div>

          {status.reason ? (
            <div
              className={`flex items-start gap-1.5 break-all ${
                status.state === 'failed'
                  ? 'text-[color:var(--xmb-danger)]'
                  : 'text-[color:var(--xmb-text-muted)]'
              }`}
            >
              {status.state === 'failed' ? (
                <ShieldAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              ) : null}
              <span>原因：{status.reason}</span>
            </div>
          ) : null}

          {status.backupPath ? (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-[color:var(--xmb-card)] px-2.5 py-1.5">
              <div className="min-w-0 flex-1 break-all font-mono text-[11px] text-[color:var(--xmb-text)]">
                备份目录：{status.backupPath}
              </div>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => {
                  void ClipboardManager.copyText(status.backupPath ?? '').then((ok) => {
                    if (ok) getMessage().success('已复制备份目录路径');
                  });
                }}
              >
                <Copy className="h-3 w-3" />
                复制路径
              </Button>
            </div>
          ) : null}

          {status.recoveryHint ? (
            <div className="break-all text-[11px] text-[color:var(--xmb-text-muted)]">
              恢复提示：{status.recoveryHint}
            </div>
          ) : null}
        </InnerTile>
      ) : null}
    </GlassCard>
  );
}
