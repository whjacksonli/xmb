import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight, Sparkles } from 'lucide-react';
import { SideDrawer } from '@/components/ui/drawer';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import type { RealityScanResult } from '@/generated/zod';
import type { RawInboundRow } from '@/lib/xray/inbound-form-adapter';
import { DEFAULT_REALITY_HOST, DEFAULT_REALITY_TARGET } from '@/lib/xray/stream-defaults';
import { vlessEncryptionAuthKind, type VlessAuthKind } from '@/lib/xray/vless-encryption';
import type { TlsFingerprint, UtlsFingerprint } from '@/schemas/protocols/security/tls';
import { HttpUtil, RandomUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { InboundFallbacksSection } from './InboundFallbacksSection';
import { InboundSecurityStep } from './InboundSecurityStep';
import { InboundTransportStep } from './InboundTransportStep';
import {
  buildInboundWirePayload,
  createNewInboundDraft,
  deriveChildFallbackDefaults,
  EMPTY_LIMIT_FALLBACK,
  extractRealityTargetHost,
  matchesVlessAuthBlock,
  parseEditingInboundDraft,
  parseJsonRecord,
  PROTOCOLS,
  SS_METHODS,
  STEPS,
  VLESS_AUTH_LABELS,
  VLESS_AUTH_OPTIONS,
  type FallbackDraftRow,
  type InboundDrawerDraft,
  type LimitFallbackDraft,
  type SiblingInboundOption,
} from './inboundDrawerForm';
import {
  createDefaultHttpUpgradeDraft,
  createDefaultHysteriaDraft,
  createDefaultXhttpDraft,
  type HttpUpgradeTransportDraft,
  type HysteriaTransportDraft,
  type XhttpTransportDraft,
} from './inboundTransportDraft';
import type { RealityPresetSelection } from './NodeRealityTab';

export type { SiblingInboundOption };

export interface NodeInboundDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  nodeId: number;
  isLocalNode: boolean;
  nodeAddress?: string;
  editingRow: (RawInboundRow & { id?: number }) | null;
  siblingInbounds?: SiblingInboundOption[];
  realityPreset?: RealityPresetSelection | null;
  onSaved: () => void;
}

export function NodeInboundDrawer({
  open,
  onOpenChange,
  nodeId,
  isLocalNode,
  nodeAddress = '',
  editingRow,
  siblingInbounds = [],
  realityPreset,
  onSaved,
}: NodeInboundDrawerProps) {
  const isEdit = editingRow != null && typeof editingRow.id === 'number';

  const [step, setStep] = useState(0);
  const [remark, setRemark] = useState('');
  const [enable, setEnable] = useState(true);
  const [protocol, setProtocol] = useState('vless');
  const [listen, setListen] = useState('');
  const [port, setPort] = useState('443');
  const [network, setNetwork] = useState('tcp');
  const [security, setSecurity] = useState('reality');

  const [vlessDecryption, setVlessDecryption] = useState('none');
  const [vlessEncryption, setVlessEncryption] = useState('none');
  const [vlessAuthPick, setVlessAuthPick] = useState<VlessAuthKind>('x25519');
  const [genVlessEncLoading, setGenVlessEncLoading] = useState(false);

  const fallbackKeyRef = useRef(0);
  const [fallbacks, setFallbacks] = useState<FallbackDraftRow[]>([]);
  const [hadStoredFallbacks, setHadStoredFallbacks] = useState(false);

  const [wsPath, setWsPath] = useState('/');
  const [wsHost, setWsHost] = useState('');
  const [grpcServiceName, setGrpcServiceName] = useState('grpc');
  const [httpUpgradeDraft, setHttpUpgradeDraft] = useState<HttpUpgradeTransportDraft>(() =>
    createDefaultHttpUpgradeDraft('/'),
  );
  const [xhttpDraft, setXhttpDraft] = useState<XhttpTransportDraft>(() =>
    createDefaultXhttpDraft('/'),
  );
  const [hysteriaDraft, setHysteriaDraft] = useState<HysteriaTransportDraft>(() =>
    createDefaultHysteriaDraft(),
  );

  const [realityTarget, setRealityTarget] = useState(DEFAULT_REALITY_TARGET);
  const [realityServerNames, setRealityServerNames] = useState(DEFAULT_REALITY_HOST);
  const [realityPrivateKey, setRealityPrivateKey] = useState('');
  const [realityPublicKey, setRealityPublicKey] = useState('');
  const [realityShortIds, setRealityShortIds] = useState('');
  const [realityFingerprint, setRealityFingerprint] = useState<UtlsFingerprint>('chrome');
  const [limitFallbackOpen, setLimitFallbackOpen] = useState(false);
  const [limitFallbackUpload, setLimitFallbackUpload] = useState<LimitFallbackDraft>({
    ...EMPTY_LIMIT_FALLBACK,
  });
  const [limitFallbackDownload, setLimitFallbackDownload] = useState<LimitFallbackDraft>({
    ...EMPTY_LIMIT_FALLBACK,
  });

  const [inlineScanQuery, setInlineScanQuery] = useState('');
  const [inlineScanning, setInlineScanning] = useState(false);
  const [inlineScanResults, setInlineScanResults] = useState<RealityScanResult[]>([]);

  const [tlsServerName, setTlsServerName] = useState('');
  const [tlsCertFile, setTlsCertFile] = useState('');
  const [tlsKeyFile, setTlsKeyFile] = useState('');
  const [tlsFingerprint, setTlsFingerprint] = useState<TlsFingerprint>('chrome');
  const [tlsCertPin, setTlsCertPin] = useState('');
  const [tlsVerifyCertByName, setTlsVerifyCertByName] = useState('');

  const [ssMethod, setSsMethod] = useState<string>('2022-blake3-aes-256-gcm');
  const [ssPassword, setSsPassword] = useState('');

  const [sniffingEnabled, setSniffingEnabled] = useState(false);
  const [shareAddrStrategy, setShareAddrStrategy] = useState<'node' | 'listen' | 'custom'>('node');
  const [shareAddr, setShareAddr] = useState('');
  const [forceDirectSub, setForceDirectSub] = useState(false);

  const [saving, setSaving] = useState(false);
  const [genKeyLoading, setGenKeyLoading] = useState(false);
  const initializedSessionRef = useRef<string | null>(null);

  const applyDraft = useCallback((draft: InboundDrawerDraft) => {
    setStep(draft.step);
    setRemark(draft.remark);
    setEnable(draft.enable);
    setProtocol(draft.protocol);
    setListen(draft.listen);
    setPort(draft.port);
    setNetwork(draft.network);
    setSecurity(draft.security);
    setVlessDecryption(draft.vlessDecryption);
    setVlessEncryption(draft.vlessEncryption);
    setVlessAuthPick(draft.vlessAuthPick);
    setWsPath(draft.wsPath);
    setWsHost(draft.wsHost);
    setGrpcServiceName(draft.grpcServiceName);
    setHttpUpgradeDraft(draft.httpUpgradeDraft);
    setXhttpDraft(draft.xhttpDraft);
    setHysteriaDraft(draft.hysteriaDraft);
    setRealityTarget(draft.realityTarget);
    setRealityServerNames(draft.realityServerNames);
    setRealityPrivateKey(draft.realityPrivateKey);
    setRealityPublicKey(draft.realityPublicKey);
    setRealityShortIds(draft.realityShortIds);
    setRealityFingerprint(draft.realityFingerprint);
    setLimitFallbackUpload(draft.limitFallbackUpload);
    setLimitFallbackDownload(draft.limitFallbackDownload);
    setLimitFallbackOpen(draft.limitFallbackOpen);
    setTlsServerName(draft.tlsServerName);
    setTlsCertFile(draft.tlsCertFile);
    setTlsKeyFile(draft.tlsKeyFile);
    setTlsFingerprint(draft.tlsFingerprint);
    setTlsCertPin(draft.tlsCertPin);
    setTlsVerifyCertByName(draft.tlsVerifyCertByName);
    if (draft.ssMethod !== undefined) {
      setSsMethod(draft.ssMethod);
    }
    if (draft.ssPassword !== undefined) {
      setSsPassword(draft.ssPassword);
    }
    setSniffingEnabled(draft.sniffingEnabled);
    setShareAddrStrategy(draft.shareAddrStrategy);
    setShareAddr(draft.shareAddr);
    setForceDirectSub(draft.forceDirectSub);
  }, []);

  const eligibleChildInbounds = useMemo(() => {
    const editingId = editingRow?.id;
    return siblingInbounds.filter((ib) => ib.id !== editingId && ib.protocol !== 'tunnel');
  }, [siblingInbounds, editingRow?.id]);

  const siblingXhttpInbounds = useMemo(() => {
    return eligibleChildInbounds.filter((ib) => {
      const st = parseJsonRecord(ib.streamSettings);
      return st.network === 'xhttp';
    });
  }, [eligibleChildInbounds]);

  const detectedVlessAuth = useMemo(
    () => vlessEncryptionAuthKind(vlessEncryption.trim()),
    [vlessEncryption],
  );

  const selectedVlessAuthLabel = useMemo(() => {
    const enc = vlessEncryption.trim();
    const dec = vlessDecryption.trim();
    if ((!enc || enc === 'none') && (!dec || dec === 'none')) {
      return '未启用 (none)';
    }
    if (detectedVlessAuth) {
      return VLESS_AUTH_LABELS[detectedVlessAuth];
    }
    return '自定义密钥';
  }, [vlessEncryption, vlessDecryption, detectedVlessAuth]);

  const hasVlessDecryption =
    protocol === 'vless' &&
    vlessDecryption.trim() !== '' &&
    vlessDecryption.trim() !== 'none';

  const canHostFallbacks =
    (protocol === 'vless' || protocol === 'trojan') &&
    !hasVlessDecryption &&
    network === 'tcp' &&
    (security === 'tls' || security === 'reality');

  const handleGenerateRealityKeys = useCallback(async (silentToast = false) => {
    setGenKeyLoading(true);
    try {
      const msg = await HttpUtil.get<{ privateKey?: string; publicKey?: string }>(
        '/panel/api/server/getNewX25519Cert',
        undefined,
        { silent: true },
      );
      if (msg.success && msg.obj?.privateKey && msg.obj?.publicKey) {
        setRealityPrivateKey(msg.obj.privateKey);
        setRealityPublicKey(msg.obj.publicKey);
        setRealityShortIds((prev) => (prev.trim() ? prev : RandomUtil.randomShortIds()));
        if (!silentToast) {
          getMessage().success('已生成 X25519 密钥对');
        }
        return;
      }
      if (!silentToast) {
        getMessage().error(msg.msg || '无法生成密钥对，请确认主控已安装 Xray');
      }
    } finally {
      setGenKeyLoading(false);
    }
  }, []);

  const handleGenerateVlessEnc = async () => {
    setGenVlessEncLoading(true);
    try {
      const msg = await HttpUtil.get<{
        auths?: Array<{ decryption: string; encryption: string; label?: string; id?: string }>;
      }>('/panel/api/server/getNewVlessEnc', undefined, { silent: true });
      if (!msg.success || !Array.isArray(msg.obj?.auths)) {
        getMessage().error(msg.msg || '无法生成 VLESS ENC 密钥，请确认主控已安装最新版 Xray');
        return;
      }
      const matched = msg.obj.auths.find((item) => matchesVlessAuthBlock(item, vlessAuthPick));
      if (!matched) {
        getMessage().error('当前 Xray 版本未返回所选算法的 VLESS ENC 密钥');
        return;
      }
      setVlessDecryption(matched.decryption);
      setVlessEncryption(matched.encryption);
      getMessage().success(`已生成 ${VLESS_AUTH_LABELS[vlessAuthPick]} 密钥对`);
    } finally {
      setGenVlessEncLoading(false);
    }
  };

  const handleClearVlessEnc = () => {
    setVlessDecryption('none');
    setVlessEncryption('none');
  };

  const loadExistingFallbacks = useCallback(async (inboundId: number) => {
    const msg = await HttpUtil.get<
      Array<{
        childId?: number;
        name?: string;
        alpn?: string;
        path?: string;
        dest?: string;
        xver?: number;
      }>
    >(`/panel/api/inbounds/${inboundId}/fallbacks`, undefined, { silent: true });
    if (!msg.success || !Array.isArray(msg.obj)) {
      setFallbacks([]);
      setHadStoredFallbacks(false);
      return;
    }
    setHadStoredFallbacks(msg.obj.length > 0);
    setFallbacks(
      msg.obj.map((r) => ({
        rowKey: `fb-${++fallbackKeyRef.current}`,
        childId: r.childId && r.childId > 0 ? r.childId : null,
        name: r.name || '',
        alpn: r.alpn || '',
        path: r.path || '',
        dest: r.dest || '',
        xver: Number(r.xver) || 0,
      })),
    );
  }, []);

  useEffect(() => {
    if (!open) {
      initializedSessionRef.current = null;
      return;
    }
    const sessionKey = isEdit
      ? `edit:${editingRow?.id ?? 0}`
      : `add:${nodeId}:${realityPreset?.target ?? ''}`;
    if (initializedSessionRef.current === sessionKey) {
      return;
    }
    initializedSessionRef.current = sessionKey;

    setInlineScanResults([]);
    setInlineScanQuery('');
    if (isEdit && editingRow) {
      const draft = parseEditingInboundDraft(editingRow);
      applyDraft(draft);
      if (
        typeof editingRow.id === 'number' &&
        (draft.protocol === 'vless' || draft.protocol === 'trojan')
      ) {
        void loadExistingFallbacks(editingRow.id);
      } else {
        setFallbacks([]);
        setHadStoredFallbacks(false);
      }
    } else {
      applyDraft(createNewInboundDraft(realityPreset));
      setFallbacks([]);
      setHadStoredFallbacks(false);
      if (realityPreset) {
        void handleGenerateRealityKeys(true);
      }
    }
  }, [
    open,
    isEdit,
    editingRow,
    nodeId,
    realityPreset,
    applyDraft,
    handleGenerateRealityKeys,
    loadExistingFallbacks,
  ]);

  const handleAddFallback = () => {
    setFallbacks((prev) => [
      ...prev,
      {
        rowKey: `fb-${++fallbackKeyRef.current}`,
        childId: null,
        name: '',
        alpn: '',
        path: '',
        dest: '',
        xver: 0,
      },
    ]);
  };

  const handleAddAllFallbacks = () => {
    setFallbacks((prev) => {
      const used = new Set(prev.map((r) => r.childId).filter((id): id is number => id != null));
      const additions = eligibleChildInbounds
        .filter((ib) => !used.has(ib.id))
        .map<FallbackDraftRow>((ib) => {
          const derived = deriveChildFallbackDefaults(eligibleChildInbounds, ib.id);
          return {
            rowKey: `fb-${++fallbackKeyRef.current}`,
            childId: ib.id,
            name: derived.name ?? '',
            alpn: derived.alpn ?? '',
            path: derived.path ?? '',
            dest: '',
            xver: derived.xver ?? 0,
          };
        });
      return additions.length > 0 ? [...prev, ...additions] : prev;
    });
  };

  const handleUpdateFallback = (rowKey: string, patch: Partial<FallbackDraftRow>) => {
    setFallbacks((prev) =>
      prev.map((r) => {
        if (r.rowKey !== rowKey) return r;
        if (
          'childId' in patch &&
          typeof patch.childId === 'number' &&
          patch.childId > 0 &&
          patch.childId !== r.childId
        ) {
          const isPristine = !r.name && !r.alpn && !r.path && !r.dest && r.xver === 0;
          if (isPristine) {
            return {
              ...r,
              ...patch,
              ...deriveChildFallbackDefaults(eligibleChildInbounds, patch.childId),
            };
          }
        }
        return { ...r, ...patch };
      }),
    );
  };

  const handleMoveFallback = (idx: number, delta: -1 | 1) => {
    setFallbacks((prev) => {
      const target = idx + delta;
      if (target < 0 || target >= prev.length) return prev;
      const next = [...prev];
      [next[idx], next[target]] = [next[target], next[idx]];
      return next;
    });
  };

  const handleRemoveFallback = (rowKey: string) => {
    setFallbacks((prev) => prev.filter((r) => r.rowKey !== rowKey));
  };

  const handleInlineRealityScan = async () => {
    setInlineScanning(true);
    try {
      const msg = await HttpUtil.post<RealityScanResult[]>(
        `/panel/api/nodes/scanReality/${nodeId}`,
        {
          targets: inlineScanQuery.trim(),
          port: 443,
          timeoutMs: 7000,
        },
        { silent: true },
      );
      if (msg.success && Array.isArray(msg.obj)) {
        setInlineScanResults(msg.obj.filter((r) => r.feasible).slice(0, 6));
        if (msg.obj.every((r) => !r.feasible)) {
          getMessage().info('未扫到满足 TLS1.3+H2+X25519 的目标，可换一批域名重试');
        }
      } else {
        getMessage().error(msg.msg || '探测失败，请确认当前节点在线');
      }
    } finally {
      setInlineScanning(false);
    }
  };

  const handleProtocolChange = (nextProto: string) => {
    setProtocol(nextProto);
    if (nextProto === 'hysteria') {
      setNetwork('hysteria');
      setSecurity('tls');
    } else if (nextProto === 'shadowsocks') {
      if (network === 'hysteria') setNetwork('tcp');
      setSecurity('none');
    } else if (nextProto === 'vmess') {
      if (network === 'hysteria') setNetwork('ws');
      if (security === 'reality') setSecurity('none');
    } else if (nextProto === 'trojan') {
      if (network === 'hysteria') setNetwork('tcp');
      if (security === 'none') setSecurity('tls');
    }
  };

  const handleSave = async () => {
    const built = buildInboundWirePayload({
      isEdit,
      editingRow,
      nodeId,
      isLocalNode,
      remark,
      enable,
      protocol,
      listen,
      port,
      network,
      security,
      vlessDecryption,
      vlessEncryption,
      hasVlessDecryption,
      canHostFallbacks,
      fallbacks,
      hadStoredFallbacks,
      wsPath,
      wsHost,
      grpcServiceName,
      httpUpgradeDraft,
      xhttpDraft,
      hysteriaDraft,
      realityTarget,
      realityServerNames,
      realityPrivateKey,
      realityPublicKey,
      realityShortIds,
      realityFingerprint,
      limitFallbackUpload,
      limitFallbackDownload,
      tlsServerName,
      tlsCertFile,
      tlsKeyFile,
      tlsFingerprint,
      tlsCertPin,
      tlsVerifyCertByName,
      ssMethod,
      ssPassword,
      sniffingEnabled,
      shareAddrStrategy,
      shareAddr,
      forceDirectSub,
    });

    if (!built.ok) {
      getMessage().error(built.error);
      setStep(built.step);
      return;
    }

    const { wire, activeFallbacks, shouldSyncFallbacks, fallbackPayload } = built;

    setSaving(true);
    try {
      if (
        isEdit &&
        typeof editingRow?.id === 'number' &&
        hadStoredFallbacks &&
        activeFallbacks.length === 0
      ) {
        const clearFbMsg = await HttpUtil.post(
          `/panel/api/inbounds/${editingRow.id}/fallbacks`,
          { fallbacks: [] },
          { silentSuccess: true },
        );
        if (!clearFbMsg?.success) return;
      }

      const url =
        isEdit && typeof editingRow?.id === 'number'
          ? `/panel/api/inbounds/update/${editingRow.id}`
          : '/panel/api/inbounds/add';
      const msg = await HttpUtil.post<{ id?: number }>(url, wire);
      if (!msg?.success) return;

      const savedId =
        isEdit && typeof editingRow?.id === 'number'
          ? editingRow.id
          : typeof msg.obj?.id === 'number'
            ? msg.obj.id
            : 0;

      if (shouldSyncFallbacks && activeFallbacks.length > 0 && savedId > 0) {
        const fbMsg = await HttpUtil.post(
          `/panel/api/inbounds/${savedId}/fallbacks`,
          fallbackPayload,
          { silentSuccess: true },
        );
        if (!fbMsg?.success) return;
      }

      onOpenChange(false);
      onSaved();
    } finally {
      setSaving(false);
    }
  };

  return (
    <SideDrawer
      open={open}
      onOpenChange={onOpenChange}
      title={isEdit ? `编辑入站 · :${editingRow?.port ?? ''}` : '在此节点新建入站'}
      description="按步骤配置协议、传输与安全，保存后自动同步至此节点。客户端可在「用户」页统一勾选挂载。"
      widthClassName="max-w-2xl"
      footer={
        <div className="flex w-full items-center justify-between gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={step === 0}
            onClick={() => setStep((s) => Math.max(0, s - 1))}
          >
            <ChevronLeft className="h-4 w-4" />
            上一步
          </Button>
          <div className="flex items-center gap-2">
            <Button variant="secondary" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            {step < STEPS.length - 1 ? (
              <Button type="button" variant="secondary" onClick={() => setStep((s) => s + 1)}>
                下一步
                <ChevronRight className="h-4 w-4" />
              </Button>
            ) : null}
            <Button disabled={saving} onClick={handleSave}>
              {saving ? '正在保存…' : isEdit ? '保存入站' : '创建入站'}
            </Button>
          </div>
        </div>
      }
    >
      <div className="space-y-4">
        <div className="grid grid-cols-2 gap-1.5 rounded-[12px] bg-[color:var(--xmb-card-inner)] p-1.5 sm:grid-cols-4">
          {STEPS.map((st) => (
            <button
              key={st.index}
              type="button"
              onClick={() => setStep(st.index)}
              className={`rounded-[8px] px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer ${
                step === st.index
                  ? 'bg-[color:var(--xmb-inbound)] text-white shadow-sm'
                  : 'text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)]'
              }`}
            >
              {st.title}
            </button>
          ))}
        </div>

        {step === 0 ? (
          <div className="space-y-4">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <label className="block space-y-1 sm:col-span-2">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  入站备注
                </span>
                <Input
                  value={remark}
                  onChange={(e) => setRemark(e.target.value)}
                  placeholder="例如 JP-VLESS-REALITY"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">协议</span>
                <NativeSelect
                  value={protocol}
                  onChange={(e) => handleProtocolChange(e.target.value)}
                >
                  {PROTOCOLS.map((p) => (
                    <option key={p.value} value={p.value}>
                      {p.label}
                    </option>
                  ))}
                </NativeSelect>
              </label>
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  监听端口 *
                </span>
                <Input
                  type="number"
                  min={1}
                  max={65535}
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                  className="tabular-nums"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  监听地址（留空默认全网卡）
                </span>
                <Input
                  value={listen}
                  onChange={(e) => setListen(e.target.value)}
                  placeholder="0.0.0.0 / ::"
                />
              </label>
            </div>

            {protocol === 'shadowsocks' ? (
              <div className="xmb-inner grid grid-cols-1 gap-3 p-3.5 sm:grid-cols-2">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">加密方式</span>
                  <NativeSelect
                    value={ssMethod}
                    onChange={(e) => {
                      const m = e.target.value;
                      setSsMethod(m);
                      setSsPassword(RandomUtil.randomShadowsocksPassword(m));
                    }}
                  >
                    {SS_METHODS.map((m) => (
                      <option key={m} value={m}>
                        {m}
                      </option>
                    ))}
                  </NativeSelect>
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">服务端主密钥</span>
                  <Input
                    value={ssPassword}
                    onChange={(e) => setSsPassword(e.target.value)}
                    className="font-mono text-xs"
                  />
                </label>
              </div>
            ) : null}

            {protocol === 'vless' ? (
              <div className="xmb-inner space-y-3 p-3.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
                      VLESS ENC（内层加密 / 抗量子密钥）
                    </span>
                    <Badge tone={hasVlessDecryption ? 'green' : 'neutral'}>
                      {selectedVlessAuthLabel}
                    </Badge>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <NativeSelect
                      aria-label="选择 VLESS ENC 算法"
                      value={vlessAuthPick}
                      onChange={(e) => setVlessAuthPick(e.target.value as VlessAuthKind)}
                      className="h-7 w-44 text-xs"
                    >
                      {VLESS_AUTH_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </NativeSelect>
                    <Button
                      type="button"
                      size="sm"
                      variant="secondary"
                      disabled={genVlessEncLoading}
                      onClick={() => {
                        void handleGenerateVlessEnc();
                      }}
                    >
                      <Sparkles className="h-3.5 w-3.5" />
                      {genVlessEncLoading ? '生成中…' : '生成密钥'}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      onClick={handleClearVlessEnc}
                    >
                      清空
                    </Button>
                  </div>
                </div>

                <p className="text-[11px] leading-relaxed text-[color:var(--xmb-text-muted)]">
                  生成一对 ENC 密钥后客户端可选用 Vision，RAW / XHTTP 等传输也可搭配安全模式「无加密」使用；订阅与分享链接会自动携带客户端加密密钥。
                </p>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      服务端解密 Decryption
                    </span>
                    <Input
                      aria-label="VLESS 服务端解密 Decryption"
                      value={vlessDecryption}
                      onChange={(e) => setVlessDecryption(e.target.value)}
                      placeholder="none"
                      className="font-mono text-xs"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      客户端加密 Encryption
                    </span>
                    <Input
                      aria-label="VLESS 客户端加密 Encryption"
                      value={vlessEncryption}
                      onChange={(e) => setVlessEncryption(e.target.value)}
                      placeholder="none"
                      className="font-mono text-xs"
                    />
                  </label>
                </div>
              </div>
            ) : null}

            {protocol === 'vless' || protocol === 'trojan' ? (
              <InboundFallbacksSection
                fallbacks={fallbacks}
                canHostFallbacks={canHostFallbacks}
                hasVlessDecryption={hasVlessDecryption}
                eligibleChildInbounds={eligibleChildInbounds}
                onAddFallback={handleAddFallback}
                onAddAllFallbacks={handleAddAllFallbacks}
                onUpdateFallback={handleUpdateFallback}
                onMoveFallback={handleMoveFallback}
                onRemoveFallback={handleRemoveFallback}
              />
            ) : null}
          </div>
        ) : null}

        {step === 1 ? (
          <InboundTransportStep
            protocol={protocol}
            network={network}
            onNetworkChange={setNetwork}
            wsPath={wsPath}
            onWsPathChange={setWsPath}
            wsHost={wsHost}
            onWsHostChange={setWsHost}
            grpcServiceName={grpcServiceName}
            onGrpcServiceNameChange={setGrpcServiceName}
            httpUpgradeDraft={httpUpgradeDraft}
            onHttpUpgradeDraftChange={setHttpUpgradeDraft}
            xhttpDraft={xhttpDraft}
            onXhttpDraftChange={setXhttpDraft}
            hysteriaDraft={hysteriaDraft}
            onHysteriaDraftChange={setHysteriaDraft}
            siblingXhttpInbounds={siblingXhttpInbounds}
            nodeAddressHint={nodeAddress}
            onFillCurrentInboundDownload={() => {
              const firstSni =
                realityServerNames
                  .split(',')
                  .map((s) => s.trim())
                  .find(Boolean) || extractRealityTargetHost(realityTarget);
              const firstSid =
                realityShortIds
                  .split(',')
                  .map((s) => s.trim())
                  .find(Boolean) || '';
              const dlSec =
                security === 'tls' || security === 'reality' ? security : 'none';
              const directAddr =
                (shareAddrStrategy === 'custom' && shareAddr.trim()) ||
                nodeAddress.trim();
              setXhttpDraft((prev) => ({
                ...prev,
                download: {
                  ...prev.download,
                  enabled: true,
                  address: directAddr || prev.download.address,
                  port: port.trim() || '443',
                  path: prev.path.trim() || '/',
                  host: prev.host.trim(),
                  xPaddingBytes: prev.xPaddingBytes.trim(),
                  security: dlSec,
                  tlsServerName: tlsServerName.trim(),
                  tlsFingerprint: tlsFingerprint || 'chrome',
                  realityPublicKey: realityPublicKey.trim(),
                  realityServerName: firstSni,
                  realityShortId: firstSid,
                  realityFingerprint: realityFingerprint || 'chrome',
                },
              }));
            }}
          />
        ) : null}

        {step === 2 ? (
          <InboundSecurityStep
            protocol={protocol}
            isLocalNode={isLocalNode}
            ssMethod={ssMethod}
            security={security}
            onSecurityChange={setSecurity}
            inlineScanQuery={inlineScanQuery}
            onInlineScanQueryChange={setInlineScanQuery}
            inlineScanning={inlineScanning}
            inlineScanResults={inlineScanResults}
            onInlineRealityScan={() => {
              void handleInlineRealityScan();
            }}
            realityTarget={realityTarget}
            onRealityTargetChange={setRealityTarget}
            realityServerNames={realityServerNames}
            onRealityServerNamesChange={setRealityServerNames}
            realityPrivateKey={realityPrivateKey}
            onRealityPrivateKeyChange={setRealityPrivateKey}
            realityPublicKey={realityPublicKey}
            onRealityPublicKeyChange={setRealityPublicKey}
            realityShortIds={realityShortIds}
            onRealityShortIdsChange={setRealityShortIds}
            realityFingerprint={realityFingerprint}
            onRealityFingerprintChange={setRealityFingerprint}
            genKeyLoading={genKeyLoading}
            onGenerateRealityKeys={(silentToast) => {
              void handleGenerateRealityKeys(silentToast);
            }}
            limitFallbackOpen={limitFallbackOpen}
            onToggleLimitFallbackOpen={() => setLimitFallbackOpen((prev) => !prev)}
            limitFallbackUpload={limitFallbackUpload}
            onLimitFallbackUploadChange={(patch) =>
              setLimitFallbackUpload((prev) => ({ ...prev, ...patch }))
            }
            limitFallbackDownload={limitFallbackDownload}
            onLimitFallbackDownloadChange={(patch) =>
              setLimitFallbackDownload((prev) => ({ ...prev, ...patch }))
            }
            tlsServerName={tlsServerName}
            onTlsServerNameChange={setTlsServerName}
            tlsFingerprint={tlsFingerprint}
            onTlsFingerprintChange={setTlsFingerprint}
            tlsCertFile={tlsCertFile}
            onTlsCertFileChange={setTlsCertFile}
            tlsKeyFile={tlsKeyFile}
            onTlsKeyFileChange={setTlsKeyFile}
            tlsCertPin={tlsCertPin}
            onTlsCertPinChange={setTlsCertPin}
            tlsVerifyCertByName={tlsVerifyCertByName}
            onTlsVerifyCertByNameChange={setTlsVerifyCertByName}
          />
        ) : null}

        {step === 3 ? (
          <div className="space-y-4">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="xmb-inner flex items-center justify-between px-3.5 py-2.5">
                <div>
                  <div className="text-sm font-medium text-[color:var(--xmb-text)]">
                    流量嗅探 Sniffing
                  </div>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">
                    HTTP / TLS / QUIC 域名识别（供节点分流规则使用）
                  </div>
                </div>
                <Switch
                  checked={sniffingEnabled}
                  onCheckedChange={setSniffingEnabled}
                  aria-label="启用流量嗅探"
                />
              </div>

              <div className="xmb-inner flex items-center justify-between px-3.5 py-2.5">
                <div>
                  <div className="text-sm font-medium text-[color:var(--xmb-text)]">
                    启用该入站
                  </div>
                  <div className="text-xs text-[color:var(--xmb-text-muted)]">
                    关闭后不写入节点运行配置
                  </div>
                </div>
                <Switch checked={enable} onCheckedChange={setEnable} aria-label="启用该入站" />
              </div>
            </div>

            <div className="xmb-inner flex items-center justify-between px-3.5 py-2.5">
              <div>
                <div className="text-sm font-medium text-[color:var(--xmb-text)]">
                  在订阅中强制保留本项
                </div>
                <div className="text-xs text-[color:var(--xmb-text-muted)]">
                  默认被转发规则指向时自动隐藏直连；开启后即使已配置中转，也在用户订阅中同时导出本入站直连链接
                </div>
              </div>
              <Switch
                checked={forceDirectSub}
                onCheckedChange={setForceDirectSub}
                aria-label="在订阅中强制保留本入站"
              />
            </div>

            <div className="xmb-inner grid grid-cols-1 gap-3 p-3.5 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs text-[color:var(--xmb-text-muted)]">
                  订阅分享链接连接地址
                </span>
                <NativeSelect
                  value={shareAddrStrategy}
                  onChange={(e) =>
                    setShareAddrStrategy(e.target.value as 'node' | 'listen' | 'custom')
                  }
                >
                  <option value="node">跟随节点对外地址 (推荐)</option>
                  <option value="listen">使用监听地址</option>
                  <option value="custom">自定义域名 / IP</option>
                </NativeSelect>
              </label>

              {shareAddrStrategy === 'custom' ? (
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    自定义订阅连接域名 / IP
                  </span>
                  <Input
                    value={shareAddr}
                    onChange={(e) => setShareAddr(e.target.value)}
                    placeholder="cdn.example.com"
                  />
                </label>
              ) : null}
            </div>
          </div>
        ) : null}
      </div>
    </SideDrawer>
  );
}
