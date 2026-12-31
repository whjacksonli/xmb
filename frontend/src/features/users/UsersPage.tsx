import { useCallback, useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Copy,
  Pencil,
  Plus,
  QrCode,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
  Users,
} from 'lucide-react';
import { useClients } from '@/hooks/useClients';
import { buildClientSubUrl } from '@/lib/clients/share-links';
import type { ClientHydrate, ClientRecord, InboundOption } from '@/schemas/client';
import { ClipboardManager, IntlUtil, SizeFormatter } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Badge } from '@/components/ui/badge';
import { Switch } from '@/components/ui/switch';
import { Modal } from '@/components/ui/dialog';
import { GlassCard } from '@/components/xmb/GlassCard';
import { StatCard } from '@/components/xmb/StatCard';
import { MetricBar } from '@/components/xmb/MetricBar';
import { UserFormDrawer, type UserSaveInput, type UserSaveResult } from './UserFormDrawer';
import { UserShareModal } from './UserShareModal';

export default function UsersPage() {
  const {
    clients,
    filtered,
    summary,
    query,
    setQuery,
    inbounds,
    loading,
    webDomain,
    subPath,
    subNoPort,
    subURI,
    publicBaseURL,
    hydrate,
    refresh,
    create,
    update,
    attach,
    detach,
    remove,
    resetTraffic,
    setEnable,
    setExternalLinks,
  } = useClients();

  const onlineSet = useMemo(() => new Set(summary.online), [summary.online]);
  const inboundsById = useMemo(() => {
    const map: Record<number, InboundOption> = {};
    for (const ib of inbounds) {
      map[ib.id] = ib;
    }
    return map;
  }, [inbounds]);

  const [searchInput, setSearchInput] = useState('');
  const [statusFilter, setStatusFilter] = useState('');

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerMode, setDrawerMode] = useState<'add' | 'edit'>('add');
  const [editingClient, setEditingClient] = useState<ClientRecord | null>(null);
  const [hydratedClient, setHydratedClient] = useState<ClientHydrate | null>(null);
  const [hydratingClient, setHydratingClient] = useState(false);

  const [shareClient, setShareClient] = useState<ClientRecord | null>(null);
  const [deletingClient, setDeletingClient] = useState<ClientRecord | null>(null);
  const [searchParams, setSearchParams] = useSearchParams();

  const applyFilter = (nextFilter: string, nextSearch = searchInput) => {
    setStatusFilter(nextFilter);
    setQuery({
      ...query,
      page: 1,
      filter: nextFilter || undefined,
      search: nextSearch.trim() || undefined,
    });
  };

  const openAdd = useCallback(() => {
    setDrawerMode('add');
    setEditingClient(null);
    setHydratedClient(null);
    setHydratingClient(false);
    setDrawerOpen(true);
  }, []);

  useEffect(() => {
    const actionParam = searchParams.get('action');
    const searchParam = searchParams.get('search');
    if (actionParam === 'add') {
      openAdd();
      const next = new URLSearchParams(searchParams);
      next.delete('action');
      setSearchParams(next, { replace: true });
      return;
    }
    if (searchParam !== null) {
      setSearchInput(searchParam);
      setQuery({
        ...query,
        page: 1,
        search: searchParam.trim() || undefined,
      });
      const next = new URLSearchParams(searchParams);
      next.delete('search');
      setSearchParams(next, { replace: true });
    }
  }, [searchParams, setSearchParams, openAdd, query, setQuery]);

  const loadHydratedClient = useCallback(
    async (email: string) => {
      setHydratingClient(true);
      try {
        const full = await hydrate(email);
        setHydratedClient(full);
      } finally {
        setHydratingClient(false);
      }
    },
    [hydrate],
  );

  const openEdit = async (c: ClientRecord) => {
    setDrawerMode('edit');
    setEditingClient(c);
    setHydratedClient(null);
    setDrawerOpen(true);
    await loadHydratedClient(c.email);
  };

  const isMutationOk = (msg: { success?: boolean; msg?: string; obj?: unknown } | null | undefined): boolean => {
    if (!msg?.success) return false;
    if (msg.obj && typeof msg.obj === 'object') {
      const errs = (msg.obj as { errors?: unknown }).errors;
      if (Array.isArray(errs) && errs.length > 0) {
        getMessage().error(String(errs[0]));
        return false;
      }
    }
    return true;
  };

  const handleSave = async (input: UserSaveInput): Promise<UserSaveResult> => {
    const targetEmail = String(input.clientPayload.email || input.originalEmail);
    if (!input.isEdit) {
      const hasCreateFlows =
        input.createInboundFlows && Object.keys(input.createInboundFlows).length > 0;
      const msg = await create({
        client: input.clientPayload,
        inboundIds: input.inboundIds,
        ...(hasCreateFlows ? { inboundFlows: input.createInboundFlows } : {}),
      });
      if (!isMutationOk(msg)) return { ok: false };
      if (input.externalLinks.length > 0) {
        const extMsg = await setExternalLinks(targetEmail, input.externalLinks, { skipInvalidate: true });
        await refresh();
        if (!isMutationOk(extMsg)) {
          const createdRecord: ClientRecord = {
            email: targetEmail,
            subId: typeof input.clientPayload.subId === 'string' ? input.clientPayload.subId : '',
            uuid: typeof input.clientPayload.id === 'string' ? input.clientPayload.id : '',
            password: typeof input.clientPayload.password === 'string' ? input.clientPayload.password : '',
            auth: typeof input.clientPayload.auth === 'string' ? input.clientPayload.auth : '',
            flow: typeof input.clientPayload.flow === 'string' ? input.clientPayload.flow : '',
            totalGB: typeof input.clientPayload.totalGB === 'number' ? input.clientPayload.totalGB : 0,
            expiryTime: typeof input.clientPayload.expiryTime === 'number' ? input.clientPayload.expiryTime : 0,
            reset: typeof input.clientPayload.reset === 'number' ? input.clientPayload.reset : 0,
            limitIp: typeof input.clientPayload.limitIp === 'number' ? input.clientPayload.limitIp : 0,
            comment: typeof input.clientPayload.comment === 'string' ? input.clientPayload.comment : '',
            enable: typeof input.clientPayload.enable === 'boolean' ? input.clientPayload.enable : true,
          };
          const fallbackFlows: Record<string, string> = {};
          if (input.resolvedInboundFlows) {
            for (const [k, v] of Object.entries(input.resolvedInboundFlows)) {
              fallbackFlows[k] = v;
            }
          }
          setDrawerMode('edit');
          setEditingClient(createdRecord);
          setHydratedClient({
            client: createdRecord,
            inboundIds: input.inboundIds,
            ...(Object.keys(fallbackFlows).length > 0 ? { inboundFlows: fallbackFlows } : {}),
            externalLinks: [],
          });
          return { ok: false, currentEmail: targetEmail };
        }
      }
      return { ok: true, currentEmail: targetEmail };
    }

    let activeEmail = input.originalEmail;
    let mutatedAny = false;
    const result: UserSaveResult = { ok: false, currentEmail: activeEmail };
    try {
      if (Object.keys(input.clientPayload).length > 0) {
        const updMsg = await update(activeEmail, input.clientPayload, { skipInvalidate: true });
        if (!isMutationOk(updMsg)) return result;
        mutatedAny = true;
        if (typeof input.clientPayload.email === 'string' && input.clientPayload.email.trim()) {
          activeEmail = input.clientPayload.email.trim();
        }
        result.clientUpdated = true;
        result.currentEmail = activeEmail;
      }
      if (input.attachIds.length > 0) {
        const attMsg = await attach(activeEmail, input.attachIds, {
          inboundFlows: input.attachInboundFlows,
          skipInvalidate: true,
        });
        if (!isMutationOk(attMsg)) return result;
        mutatedAny = true;
        result.attachedIds = input.attachIds;
      }
      if (input.detachIds.length > 0) {
        const detMsg = await detach(activeEmail, input.detachIds, { skipInvalidate: true });
        if (!isMutationOk(detMsg)) return result;
        mutatedAny = true;
        result.detachedIds = input.detachIds;
      }
      if (input.externalLinksChanged) {
        const extMsg = await setExternalLinks(activeEmail, input.externalLinks, { skipInvalidate: true });
        if (!isMutationOk(extMsg)) return result;
        mutatedAny = true;
        result.externalLinksSaved = true;
      }
      result.ok = true;
      return result;
    } finally {
      if (mutatedAny) {
        await refresh();
      }
    }
  };

  const copySub = async (c: ClientRecord) => {
    const url = buildClientSubUrl(c.subId, { subPath, webDomain, subNoPort, subURI, publicBaseURL });
    if (!url) {
      getMessage().warning('该用户尚未生成订阅后缀 SubID');
      return;
    }
    const ok = await ClipboardManager.copyText(url);
    if (ok) getMessage().success('已复制订阅链接');
  };

  const confirmDelete = async () => {
    if (!deletingClient) return;
    const msg = await remove(deletingClient.email);
    if (msg?.success) {
      setDeletingClient(null);
    }
  };

  const totalPages = Math.max(1, Math.ceil((filtered || 0) / (query.pageSize || 25)));

  useEffect(() => {
    if (!loading && query.page > 1 && query.page > totalPages) {
      setQuery({ ...query, page: totalPages });
    }
  }, [loading, query, setQuery, totalPages]);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-bold text-[color:var(--xmb-text)]">用户与订阅</h1>
          <p className="text-xs text-[color:var(--xmb-text-muted)]">
            全局统一管理客户端凭证、跨节点入站挂载、流量限额与订阅分发
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="secondary" size="sm" onClick={() => void refresh()}>
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button size="sm" onClick={openAdd}>
            <Plus className="h-4 w-4" />
            新增用户
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <StatCard
          label="总用户数"
          value={summary.total}
          subtitle={`正常活跃 ${summary.active}`}
          icon={<Users className="h-4 w-4" />}
          accentVar="var(--xmb-inbound)"
        />
        <StatCard
          label="当前在线"
          value={summary.online.length}
          subtitle="跨节点实时连接汇总"
          accentVar="var(--xmb-online)"
        />
        <StatCard
          label="临近到期 / 额度"
          value={summary.expiring.length}
          subtitle="提前预警续期"
          accentVar="var(--xmb-warn)"
        />
        <StatCard
          label="已耗尽 / 停用"
          value={summary.depleted.length + summary.deactive.length}
          subtitle={`耗尽 ${summary.depleted.length} · 停用 ${summary.deactive.length}`}
          accentVar="var(--xmb-danger)"
        />
      </div>

      <GlassCard className="flex flex-wrap items-center justify-between gap-3 p-3">
        <div className="flex flex-wrap items-center gap-1.5">
          {(
            [
              ['', '全部'],
              ['online', '在线'],
              ['active', '活跃'],
              ['depleted', '已耗尽/过期'],
              ['deactive', '已停用'],
            ] as const
          ).map(([key, label]) => (
            <button
              key={key}
              type="button"
              onClick={() => applyFilter(key)}
              className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                statusFilter === key
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'bg-[color:var(--xmb-card-inner)] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)]'
              }`}
            >
              {label}
            </button>
          ))}
        </div>

        <form
          onSubmit={(e) => {
            e.preventDefault();
            applyFilter(statusFilter, searchInput);
          }}
          className="relative w-56 sm:w-64"
        >
          <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-[color:var(--xmb-text-muted)]" />
          <Input
            value={searchInput}
            onChange={(e) => {
              setSearchInput(e.target.value);
              if (e.target.value === '') applyFilter(statusFilter, '');
            }}
            placeholder="搜索用户 Email / 备注回车..."
            className="h-8 pl-8 text-xs"
          />
        </form>
      </GlassCard>

      <GlassCard className="overflow-x-auto p-0">
        <table className="w-full text-left text-sm">
          <thead>
            <tr className="border-b border-[color:var(--xmb-border-subtle)] text-xs text-[color:var(--xmb-text-muted)]">
              <th className="px-4 py-3 font-medium">启用</th>
              <th className="px-4 py-3 font-medium">用户标识</th>
              <th className="px-4 py-3 font-medium">已用 / 额度</th>
              <th className="px-4 py-3 font-medium">到期时间</th>
              <th className="px-4 py-3 font-medium">挂载入站</th>
              <th className="px-4 py-3 text-right font-medium">订阅与操作</th>
            </tr>
          </thead>
          <tbody>
            {clients.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-12 text-center text-sm text-[color:var(--xmb-text-muted)]">
                  暂无用户记录，点击右上角「新增用户」创建并分发订阅
                </td>
              </tr>
            ) : (
              clients.map((c) => {
                const used = (c.traffic?.up || 0) + (c.traffic?.down || 0);
                const quota = c.totalGB || c.traffic?.total || 0;
                const isOnline = onlineSet.has(c.email);
                const attachedCount = c.inboundIds?.length || 0;
                const expiry = c.expiryTime || c.traffic?.expiryTime || 0;
                const expired = expiry > 0 && expiry <= Date.now();

                return (
                  <tr
                    key={c.email}
                    className="border-b border-[color:var(--xmb-border-subtle)] last:border-b-0 hover:bg-[color:var(--xmb-card-inner)]"
                  >
                    <td className="px-4 py-3">
                      <Switch
                        checked={c.enable ?? true}
                        aria-label={`启用用户 ${c.email}`}
                        onCheckedChange={(checked) => {
                          void setEnable(c, checked);
                        }}
                      />
                    </td>
                    <td className="px-4 py-3">
                      <div className="flex items-center gap-2">
                        <span className="font-medium text-[color:var(--xmb-text)]">{c.email}</span>
                        {isOnline ? <Badge tone="green">在线</Badge> : null}
                        {expired ? <Badge tone="red">已过期</Badge> : null}
                      </div>
                      {c.comment ? (
                        <div className="text-xs text-[color:var(--xmb-text-muted)]">{c.comment}</div>
                      ) : null}
                    </td>
                    <td className="px-4 py-3 min-w-[170px]">
                      <div className="flex flex-col gap-1">
                        <div className="flex justify-between text-[11px] tabular-nums">
                          <span>{SizeFormatter.sizeFormat(used)}</span>
                          <span className="text-[color:var(--xmb-text-muted)]">
                            {quota > 0 ? SizeFormatter.sizeFormat(quota) : '不限'}
                          </span>
                        </div>
                        <MetricBar used={used} total={quota} />
                      </div>
                    </td>
                    <td className="px-4 py-3 text-xs text-[color:var(--xmb-text-muted)] tabular-nums">
                      {expiry > 0 ? IntlUtil.formatDate(expiry) : '长期有效'}
                    </td>
                    <td className="px-4 py-3 text-xs tabular-nums">
                      <Badge tone={attachedCount > 0 ? 'primary' : 'neutral'}>
                        {attachedCount} 个入站
                      </Badge>
                    </td>
                    <td className="px-4 py-3 text-right">
                      <div className="inline-flex items-center gap-1">
                        <Button
                          variant="secondary"
                          size="sm"
                          onClick={() => void copySub(c)}
                        >
                          <Copy className="h-3.5 w-3.5" />
                          复制订阅
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          title="二维码与全部节点链接"
                          aria-label="二维码与全部节点链接"
                          onClick={() => setShareClient(c)}
                        >
                          <QrCode className="h-4 w-4" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          title="清零流量"
                          aria-label="清零流量"
                          onClick={() => void resetTraffic(c)}
                        >
                          <RotateCcw className="h-3.5 w-3.5" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          title="编辑用户"
                          aria-label="编辑用户"
                          onClick={() => void openEdit(c)}
                        >
                          <Pencil className="h-3.5 w-3.5" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          title="删除用户"
                          aria-label="删除用户"
                          onClick={() => setDeletingClient(c)}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                        </Button>
                      </div>
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </GlassCard>

      {totalPages > 1 ? (
        <div className="flex items-center justify-end gap-2 text-xs">
          <Button
            variant="secondary"
            size="sm"
            disabled={query.page <= 1}
            onClick={() => setQuery({ ...query, page: query.page - 1 })}
          >
            上一页
          </Button>
          <span className="text-[color:var(--xmb-text-muted)] tabular-nums">
            第 {query.page} / {totalPages} 页
          </span>
          <Button
            variant="secondary"
            size="sm"
            disabled={query.page >= totalPages}
            onClick={() => setQuery({ ...query, page: query.page + 1 })}
          >
            下一页
          </Button>
        </div>
      ) : null}

      <UserFormDrawer
        open={drawerOpen}
        onOpenChange={setDrawerOpen}
        mode={drawerMode}
        client={editingClient}
        hydrated={hydratedClient}
        hydrating={hydratingClient}
        onRetryHydrate={
          editingClient ? () => void loadHydratedClient(editingClient.email) : undefined
        }
        inbounds={inbounds}
        onSave={handleSave}
      />

      <UserShareModal
        open={shareClient != null}
        onOpenChange={(open) => {
          if (!open) setShareClient(null);
        }}
        client={shareClient}
        inboundsById={inboundsById}
        subPath={subPath}
        webDomain={webDomain}
        subNoPort={subNoPort}
        subURI={subURI}
        publicBaseURL={publicBaseURL}
      />

      <Modal
        open={deletingClient != null}
        onOpenChange={(open) => {
          if (!open) setDeletingClient(null);
        }}
        title={`删除用户「${deletingClient?.email ?? ''}」`}
        description="将从主控及所有已挂载节点入站中移除该客户端配置。"
        footer={
          <>
            <Button variant="secondary" onClick={() => setDeletingClient(null)}>
              取消
            </Button>
            <Button variant="danger" onClick={confirmDelete}>
              确认删除
            </Button>
          </>
        }
      >
        <p className="text-xs text-[color:var(--xmb-text-muted)]">删除后该用户的订阅链接立即失效。</p>
      </Modal>
    </div>
  );
}
