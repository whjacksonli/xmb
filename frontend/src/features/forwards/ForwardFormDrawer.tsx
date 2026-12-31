import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import dayjs from 'dayjs';
import { keys } from '@/api/queryKeys';
import { fetchForwardsList } from '@/api/queries/useForwardsQuery';
import type { InboundOption } from '@/schemas/client';
import type { ClientRecord, Node } from '@/generated/zod';
import { ForwardSchema, type Forward, type ForwardFormInput } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { parseMsg } from '@/utils/zodValidate';
import { Button } from '@/components/ui/button';
import { Input, Textarea } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { SideDrawer } from '@/components/ui/drawer';
import { InnerTile } from '@/components/xmb/GlassCard';
import {
  EXTERNAL_SS_CIPHERS,
  buildExternalProxyUriFromState,
  createDefaultExternalProxyState,
  parseExternalProxyUriToState,
  type ExternalProxyFormMode,
  type ExternalProxyFormState,
} from '@/lib/xray/external-target-uri';
import {
  ForwardXhttpSubSection,
  createDefaultForwardXhttpSubDraft,
  deriveForwardXhttpDraftFromInboundStream,
  parseForwardXhttpSubDraft,
  serializeForwardXhttpSubDraft,
  validateForwardXhttpSubDraft,
  type ForwardXhttpSubDraft,
} from './ForwardXhttpSubSection';

const GB_BYTES = 1073741824;

export interface ForwardFormDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingForward?: Forward | null;
  presetRelayNodeId?: number;
  presetTargetInboundId?: number;
  presetTargetForwardId?: number;
  presetTargetNodeId?: number;
  nodes: Node[];
  inbounds: InboundOption[];
  forwards?: Forward[];
  onSaved?: (saved: Forward) => void;
}

export function ForwardFormDrawer({
  open,
  onOpenChange,
  editingForward,
  presetRelayNodeId,
  presetTargetInboundId,
  presetTargetForwardId,
  presetTargetNodeId,
  nodes,
  inbounds,
  forwards: forwardsProp,
  onSaved,
}: ForwardFormDrawerProps) {
  const queryClient = useQueryClient();
  const isEdit = Boolean(editingForward && editingForward.id > 0);

  const forwardsQuery = useQuery({
    queryKey: keys.forwards.list(),
    queryFn: fetchForwardsList,
    enabled: open && forwardsProp === undefined,
    staleTime: 8000,
  });
  const allForwards = useMemo(
    () => forwardsProp ?? forwardsQuery.data ?? [],
    [forwardsProp, forwardsQuery.data],
  );

  const clientsQuery = useQuery({
    queryKey: keys.clients.all(),
    enabled: open,
    queryFn: async (): Promise<ClientRecord[]> => {
      const msg = await HttpUtil.get<ClientRecord[]>('/panel/api/clients/list', undefined, {
        silent: true,
      });
      if (!msg?.success || !Array.isArray(msg.obj)) return [];
      return msg.obj;
    },
    staleTime: 15000,
  });

  const sortedRelayNodes = useMemo(() => {
    return [...nodes].sort((a, b) => {
      const aLocal = a.mode === 'local' ? 0 : 1;
      const bLocal = b.mode === 'local' ? 0 : 1;
      if (aLocal !== bLocal) return aLocal - bLocal;
      if ((a.sortOrder || 0) !== (b.sortOrder || 0)) return (a.sortOrder || 0) - (b.sortOrder || 0);
      return a.id - b.id;
    });
  }, [nodes]);

  const nodesById = useMemo(() => {
    const map = new Map<number, Node>();
    for (const n of nodes) map.set(n.id, n);
    return map;
  }, [nodes]);

  const localNodeId = useMemo(
    () => nodes.find((n) => n.mode === 'local')?.id ?? 0,
    [nodes],
  );

  const selectableInbounds = useMemo(
    () => inbounds.filter((ib) => ib.protocol !== 'tunnel'),
    [inbounds],
  );

  const [relayNodeId, setRelayNodeId] = useState<number>(0);
  const [listenPortText, setListenPortText] = useState<string>('');
  const [network, setNetwork] = useState<'tcp,udp' | 'tcp' | 'udp'>('tcp,udp');
  const [targetMode, setTargetMode] = useState<'inbound' | 'forward' | 'custom'>('inbound');
  const [targetInboundId, setTargetInboundId] = useState<number>(0);
  const [targetForwardId, setTargetForwardId] = useState<number>(0);
  const [targetHost, setTargetHost] = useState<string>('');
  const [targetPortText, setTargetPortText] = useState<string>('443');
  const [customNextHopHost, setCustomNextHopHost] = useState<string>('');
  const [extProxy, setExtProxy] = useState<ExternalProxyFormState>(() =>
    createDefaultExternalProxyState(),
  );
  const [pasteImportText, setPasteImportText] = useState<string>('');
  const [subRemark, setSubRemark] = useState<string>('');
  const [clientId, setClientId] = useState<number>(0);
  const [remark, setRemark] = useState<string>('');
  const [quotaGBText, setQuotaGBText] = useState<string>('0');
  const [expiryInput, setExpiryInput] = useState<string>('');
  const [enable, setEnable] = useState<boolean>(true);
  const [forceDirectSub, setForceDirectSub] = useState<boolean>(false);
  const [xhttpSubDraft, setXhttpSubDraft] = useState<ForwardXhttpSubDraft>(() =>
    createDefaultForwardXhttpSubDraft(),
  );
  const [xhttpAutoFillLoading, setXhttpAutoFillLoading] = useState<boolean>(false);
  const [submitting, setSubmitting] = useState<boolean>(false);
  const initializedSessionRef = useRef<string | null>(null);

  const inboundById = useMemo(() => {
    const map = new Map<number, InboundOption>();
    for (const ib of selectableInbounds) map.set(ib.id, ib);
    return map;
  }, [selectableInbounds]);

  const forwardById = useMemo(() => {
    const map = new Map<number, Forward>();
    for (const f of allForwards) map.set(f.id, f);
    return map;
  }, [allForwards]);

  const selectableForwards = useMemo(() => {
    const selfId = editingForward?.id ?? 0;
    return allForwards.filter((cand) => {
      if (selfId > 0 && cand.id === selfId) return false;
      if (relayNodeId > 0 && cand.relayNodeId === relayNodeId) return false;
      const visitedFwds = new Set<number>();
      if (selfId > 0) visitedFwds.add(selfId);
      const visitedNodes = new Set<number>();
      if (relayNodeId > 0) visitedNodes.add(relayNodeId);
      let curr: Forward | undefined = cand;
      for (let depth = 0; depth < 16 && curr; depth += 1) {
        if (visitedFwds.has(curr.id) || visitedNodes.has(curr.relayNodeId)) {
          return false;
        }
        visitedFwds.add(curr.id);
        visitedNodes.add(curr.relayNodeId);
        if (curr.targetForwardId && curr.targetForwardId > 0) {
          curr = forwardById.get(curr.targetForwardId);
          continue;
        }
        if (curr.targetInboundId && curr.targetInboundId > 0) {
          const termIb = inboundById.get(curr.targetInboundId);
          if (termIb) {
            const termNodeId = termIb.nodeId && termIb.nodeId > 0 ? termIb.nodeId : localNodeId;
            if (visitedNodes.has(termNodeId)) return false;
          }
        }
        break;
      }
      return true;
    });
  }, [allForwards, editingForward?.id, relayNodeId, forwardById, inboundById, localNodeId]);

  useEffect(() => {
    if (!open) {
      initializedSessionRef.current = null;
      return;
    }

    const sessionKey = editingForward
      ? `edit:${editingForward.id}`
      : `add:${presetRelayNodeId ?? 0}:${presetTargetInboundId ?? 0}:${presetTargetForwardId ?? 0}:${presetTargetNodeId ?? 0}`;

    if (initializedSessionRef.current !== sessionKey) {
      initializedSessionRef.current = sessionKey;

      if (editingForward) {
        setRelayNodeId(editingForward.relayNodeId);
        setListenPortText(String(editingForward.listenPort));
        const net =
          editingForward.network === 'tcp' || editingForward.network === 'udp'
            ? editingForward.network
            : 'tcp,udp';
        setNetwork(net);
        if (editingForward.targetInboundId && editingForward.targetInboundId > 0) {
          setTargetMode('inbound');
          setTargetInboundId(editingForward.targetInboundId);
          setTargetForwardId(0);
        } else if (editingForward.targetForwardId && editingForward.targetForwardId > 0) {
          setTargetMode('forward');
          setTargetForwardId(editingForward.targetForwardId);
          setTargetInboundId(0);
        } else {
          setTargetMode('custom');
          setTargetInboundId(0);
          setTargetForwardId(0);
        }
        setTargetHost(editingForward.targetHost || '');
        setTargetPortText(String(editingForward.targetPort || 443));
        setCustomNextHopHost(
          editingForward.targetHostCustom ? editingForward.targetHost || '' : '',
        );
        if (editingForward.externalLink) {
          const parsedExt = parseExternalProxyUriToState(editingForward.externalLink);
          if (parsedExt) {
            setExtProxy(parsedExt.state);
          } else {
            setExtProxy({
              ...createDefaultExternalProxyState(),
              mode: 'raw',
              rawUri: editingForward.externalLink,
            });
          }
        } else {
          setExtProxy(createDefaultExternalProxyState());
        }
        setPasteImportText('');
        setSubRemark(editingForward.subRemark || '');
        setClientId(editingForward.clientId ?? 0);
        setRemark(editingForward.remark || '');
        const gb =
          editingForward.totalBytes > 0
            ? Number((editingForward.totalBytes / GB_BYTES).toFixed(2))
            : 0;
        setQuotaGBText(String(gb));
        setExpiryInput(
          editingForward.expiryTime > 0
            ? dayjs(editingForward.expiryTime).format('YYYY-MM-DDTHH:mm')
            : '',
        );
        setEnable(editingForward.enable);
        setForceDirectSub(Boolean(editingForward.forceDirectSub));
        setXhttpSubDraft(parseForwardXhttpSubDraft(editingForward.xhttpSubConfig));
        return;
      }

      const defaultRelay = presetRelayNodeId || sortedRelayNodes[0]?.id || 0;
      const nodeScopedIb =
        presetTargetNodeId && presetTargetNodeId > 0
          ? selectableInbounds.find((ib) => {
              const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localNodeId;
              return nid === presetTargetNodeId;
            })?.id ?? 0
          : 0;
      const nodeScopedFwd =
        presetTargetNodeId && presetTargetNodeId > 0
          ? allForwards.find(
              (f) => f.relayNodeId === presetTargetNodeId && f.relayNodeId !== defaultRelay,
            )?.id ?? 0
          : 0;

      const defaultIb =
        presetTargetInboundId ||
        nodeScopedIb ||
        selectableInbounds.find((ib) => {
          const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localNodeId;
          return nid !== defaultRelay;
        })?.id ||
        selectableInbounds[0]?.id ||
        0;

      const defaultFwd =
        presetTargetForwardId ||
        nodeScopedFwd ||
        allForwards.find((f) => f.relayNodeId !== defaultRelay)?.id ||
        0;

      setRelayNodeId(defaultRelay);
      setListenPortText('');
      setNetwork('tcp,udp');
      if (presetTargetForwardId && presetTargetForwardId > 0) {
        setTargetMode('forward');
        setTargetForwardId(presetTargetForwardId);
        setTargetInboundId(defaultIb);
      } else if (
        presetTargetNodeId &&
        presetTargetNodeId > 0 &&
        !presetTargetInboundId &&
        nodeScopedIb === 0 &&
        nodeScopedFwd > 0
      ) {
        setTargetMode('forward');
        setTargetForwardId(nodeScopedFwd);
        setTargetInboundId(defaultIb);
      } else if (defaultIb > 0 || selectableInbounds.length === 0) {
        setTargetMode('inbound');
        setTargetInboundId(defaultIb);
        setTargetForwardId(defaultFwd);
      } else {
        setTargetMode('custom');
        setTargetInboundId(0);
        setTargetForwardId(defaultFwd);
      }
      setTargetHost('');
      setTargetPortText('443');
      setCustomNextHopHost('');
      setExtProxy(createDefaultExternalProxyState());
      setPasteImportText('');
      setSubRemark('');
      setClientId(0);
      setRemark('');
      setQuotaGBText('0');
      setExpiryInput('');
      setEnable(true);
      setForceDirectSub(false);
      setXhttpSubDraft(createDefaultForwardXhttpSubDraft());
      return;
    }

    if (!editingForward) {
      if (relayNodeId <= 0 && sortedRelayNodes.length > 0) {
        const fallbackRelay = presetRelayNodeId || sortedRelayNodes[0]?.id || 0;
        if (fallbackRelay > 0) {
          setRelayNodeId(fallbackRelay);
        }
      }
      if (targetMode === 'inbound' && targetInboundId <= 0 && selectableInbounds.length > 0) {
        const effectiveRelay =
          relayNodeId > 0 ? relayNodeId : presetRelayNodeId || sortedRelayNodes[0]?.id || 0;
        const fallbackIb =
          presetTargetInboundId ||
          selectableInbounds.find((ib) => {
            const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localNodeId;
            return nid !== effectiveRelay;
          })?.id ||
          selectableInbounds[0]?.id ||
          0;
        if (fallbackIb > 0) {
          setTargetInboundId(fallbackIb);
        }
      }
      if (targetMode === 'forward' && targetForwardId <= 0 && selectableForwards.length > 0) {
        const fallbackFwd = presetTargetForwardId || selectableForwards[0]?.id || 0;
        if (fallbackFwd > 0) {
          setTargetForwardId(fallbackFwd);
        }
      }
    }
  }, [
    open,
    editingForward,
    presetRelayNodeId,
    presetTargetInboundId,
    presetTargetForwardId,
    presetTargetNodeId,
    sortedRelayNodes,
    selectableInbounds,
    selectableForwards,
    allForwards,
    localNodeId,
    relayNodeId,
    targetMode,
    targetInboundId,
    targetForwardId,
  ]);

  const selectedInboundPreview = useMemo(() => {
    if (targetMode !== 'inbound' || targetInboundId <= 0) return null;
    const ib = selectableInbounds.find((item) => item.id === targetInboundId);
    if (!ib) return null;
    const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localNodeId;
    const landingNode = nodesById.get(nid);
    const host =
      (ib.shareAddrStrategy === 'custom' && ib.shareAddr) ||
      ib.nodeAddress ||
      landingNode?.publicHost ||
      landingNode?.address ||
      landingNode?.remoteIp ||
      '待设置对外地址';
    const protocol = (ib.protocol || 'vless').toUpperCase();
    return {
      nodeName: landingNode?.name || '主控',
      inboundLabel: ib.remark || ib.tag || `:${ib.port ?? 0}`,
      endpoint: `${host}:${ib.port ?? 0}`,
      protocol,
    };
  }, [targetMode, targetInboundId, selectableInbounds, localNodeId, nodesById]);

  const selectedForwardPreview = useMemo(() => {
    if (targetMode !== 'forward' || targetForwardId <= 0) return null;
    const tf = forwardById.get(targetForwardId);
    if (!tf) return null;
    const nextNode = nodesById.get(tf.relayNodeId);
    const entryNode = nodesById.get(relayNodeId);
    const host =
      tf.relayPublicHost ||
      nextNode?.publicHost ||
      nextNode?.address ||
      nextNode?.remoteIp ||
      '待设置对外地址';
    const downstreamChain =
      tf.chainDisplay ||
      `${nextNode?.name || `#${tf.relayNodeId}`} → ${tf.landingNodeName || tf.targetHost}`;
    const fullChain = entryNode ? `${entryNode.name} → ${downstreamChain}` : downstreamChain;
    return {
      nextNodeName: nextNode?.name || tf.relayNodeName || `#${tf.relayNodeId}`,
      endpoint: `${host}:${tf.listenPort}`,
      fullChain,
      brokenReason: tf.upstreamBrokenReason || (!tf.enable || tf.autoDisabled ? '目标转发当前已停用' : ''),
    };
  }, [targetMode, targetForwardId, forwardById, nodesById, relayNodeId]);

  const isTargetForwardMissing =
    targetMode === 'forward' && targetForwardId > 0 && !forwardById.has(targetForwardId);

  const selectedRelayNode = relayNodeId > 0 ? nodesById.get(relayNodeId) : undefined;
  const isExternalRelay = selectedRelayNode?.mode === 'external';

  const resolvedTerminalInbound = useMemo((): InboundOption | undefined => {
    if (targetMode === 'inbound' && targetInboundId > 0) {
      return inboundById.get(targetInboundId);
    }
    if (targetMode === 'forward' && targetForwardId > 0) {
      const visited = new Set<number>();
      let curr = forwardById.get(targetForwardId);
      for (let depth = 0; depth < 16 && curr; depth += 1) {
        if (visited.has(curr.id)) break;
        visited.add(curr.id);
        if (curr.targetInboundId && curr.targetInboundId > 0) {
          return inboundById.get(curr.targetInboundId);
        }
        if (curr.targetForwardId && curr.targetForwardId > 0) {
          curr = forwardById.get(curr.targetForwardId);
          continue;
        }
        break;
      }
    }
    return undefined;
  }, [targetMode, targetInboundId, targetForwardId, inboundById, forwardById]);

  const showXhttpSubSection = useMemo(() => {
    if (xhttpSubDraft.enabled) return true;
    if (targetMode === 'inbound' || targetMode === 'forward') {
      if (!resolvedTerminalInbound) {
        return targetMode === 'forward' && targetForwardId > 0;
      }
      const proto = (resolvedTerminalInbound.protocol || '').toLowerCase();
      if (proto !== 'vless' && proto !== 'trojan' && proto !== 'vmess') return false;
      const net = (resolvedTerminalInbound.network || '').toLowerCase();
      return !net || net === 'xhttp';
    }
    return extProxy.mode === 'vless' || extProxy.mode === 'raw';
  }, [xhttpSubDraft.enabled, targetMode, resolvedTerminalInbound, targetForwardId, extProxy.mode]);

  const canAutoFillXhttp = useMemo(() => {
    if (targetMode === 'inbound' || targetMode === 'forward') {
      return Boolean(resolvedTerminalInbound && resolvedTerminalInbound.id > 0);
    }
    return Boolean(targetHost.trim());
  }, [targetMode, resolvedTerminalInbound, targetHost]);

  const handleAutoFillXhttpFromTarget = async () => {
    if (targetMode === 'custom') {
      const dlSec =
        extProxy.security === 'tls' || extProxy.security === 'none'
          ? extProxy.security
          : 'reality';
      setXhttpSubDraft((prev) => ({
        ...prev,
        enabled: true,
        downlinkAddress: targetHost.trim() || prev.downlinkAddress,
        downlinkPort: targetPortText.trim() || prev.downlinkPort || '443',
        downlinkPath: extProxy.transportPath.trim() || prev.downlinkPath || '/',
        downlinkHost: extProxy.transportHost.trim() || prev.downlinkHost,
        downlinkSecurity: dlSec,
        downlinkSni: extProxy.sni.trim() || prev.downlinkSni,
        downlinkFingerprint: extProxy.fingerprint.trim() || 'chrome',
        downlinkAlpn: extProxy.alpn.trim() || 'h2,http/1.1',
        downlinkPublicKey: extProxy.realityPublicKey.trim() || prev.downlinkPublicKey,
        downlinkShortId: extProxy.realityShortId.trim() || prev.downlinkShortId,
      }));
      return;
    }

    const termIb = resolvedTerminalInbound;
    if (!termIb) return;
    const nid = termIb.nodeId && termIb.nodeId > 0 ? termIb.nodeId : localNodeId;
    const landingNode = nodesById.get(nid);
    const directHost =
      (termIb.shareAddrStrategy === 'custom' && termIb.shareAddr) ||
      termIb.nodeAddress ||
      landingNode?.publicHost ||
      landingNode?.address ||
      landingNode?.remoteIp ||
      '';
    const directPort = termIb.port && termIb.port > 0 ? termIb.port : 443;

    setXhttpAutoFillLoading(true);
    try {
      const msg = await HttpUtil.get<{ streamSettings?: unknown; port?: number }>(
        `/panel/api/inbounds/get/${termIb.id}`,
        undefined,
        { silent: true },
      );
      if (msg?.success && msg.obj) {
        setXhttpSubDraft((prev) =>
          deriveForwardXhttpDraftFromInboundStream(
            prev,
            msg.obj?.streamSettings,
            directHost,
            msg.obj?.port || directPort,
          ),
        );
      } else {
        setXhttpSubDraft((prev) => ({
          ...prev,
          enabled: true,
          downlinkAddress: directHost || prev.downlinkAddress,
          downlinkPort: String(directPort),
        }));
      }
    } finally {
      setXhttpAutoFillLoading(false);
    }
  };

  const handleImportExternalUri = (rawText: string) => {
    const clean = rawText.trim();
    if (!clean) {
      getMessage().warning('请先粘贴分享链接');
      return;
    }
    const parsed = parseExternalProxyUriToState(clean);
    if (!parsed) {
      getMessage().error('未能识别分享链接，支持 ss://、vless://、trojan://、vmess://、hysteria2://');
      return;
    }
    setExtProxy(parsed.state);
    if (parsed.host) setTargetHost(parsed.host);
    if (parsed.port > 0) setTargetPortText(String(parsed.port));
    if (!remark.trim() && parsed.remark) {
      setRemark(parsed.remark);
    }
    setPasteImportText('');
    getMessage().success('已从分享链接导入目标地址、端口与协议参数');
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (relayNodeId <= 0) {
      getMessage().error('请选择中转节点');
      return;
    }
    const listenPort = listenPortText.trim() === '' ? 0 : Number(listenPortText);
    if (isExternalRelay) {
      if (Number.isNaN(listenPort) || listenPort < 1 || listenPort > 65535) {
        getMessage().error('自定义前置机必须填写已配置的转发监听端口（1–65535）');
        return;
      }
    } else if (Number.isNaN(listenPort) || listenPort < 0 || listenPort > 65535) {
      getMessage().error('监听端口需留空自动分配或填写 1–65535');
      return;
    }
    if (targetMode === 'inbound' && targetInboundId <= 0) {
      getMessage().error('请选择目标节点入站');
      return;
    }
    if (targetMode === 'forward') {
      if (targetForwardId <= 0 || !forwardById.has(targetForwardId)) {
        getMessage().error('请选择有效的目标转发规则');
        return;
      }
      if (!selectableForwards.some((f) => f.id === targetForwardId)) {
        getMessage().error('所选转发规则会形成环形链路，请更换目标');
        return;
      }
    }
    let resolvedExternalLink = '';
    if (targetMode === 'custom') {
      let effHost = targetHost.trim();
      let effPort = Number(targetPortText);
      if (extProxy.mode === 'raw' && extProxy.rawUri.trim()) {
        const parsedRaw = parseExternalProxyUriToState(extProxy.rawUri.trim());
        if (!effHost && parsedRaw?.host) effHost = parsedRaw.host;
        if ((!effPort || Number.isNaN(effPort)) && parsedRaw?.port) effPort = parsedRaw.port;
      }
      if (!effHost || Number.isNaN(effPort) || effPort < 1 || effPort > 65535) {
        getMessage().error('请填写有效的外部目标地址和端口');
        return;
      }
      const builtExt = buildExternalProxyUriFromState(
        extProxy,
        effHost,
        effPort,
        remark.trim() || effHost,
      );
      if (builtExt.error) {
        getMessage().error(builtExt.error);
        return;
      }
      resolvedExternalLink = builtExt.uri;
      if (effHost !== targetHost) setTargetHost(effHost);
      if (String(effPort) !== targetPortText) setTargetPortText(String(effPort));
    }

    const xhttpValidationErr = validateForwardXhttpSubDraft(xhttpSubDraft);
    if (xhttpValidationErr) {
      getMessage().error(xhttpValidationErr);
      return;
    }
    const serializedXhttpSub = serializeForwardXhttpSubDraft(
      xhttpSubDraft,
      Boolean(editingForward?.xhttpSubConfig?.enabled),
    );

    const gbVal = isExternalRelay ? 0 : Number(quotaGBText || '0');
    const totalBytes = gbVal > 0 ? Math.round(gbVal * GB_BYTES) : 0;
    const expiryTime = isExternalRelay || !expiryInput ? 0 : dayjs(expiryInput).valueOf();
    const hasCustomNextHost =
      (targetMode === 'inbound' || targetMode === 'forward') &&
      customNextHopHost.trim() !== '';

    const payload: ForwardFormInput = {
      relayNodeId,
      listenPort,
      network,
      targetInboundId: targetMode === 'inbound' ? targetInboundId : null,
      targetForwardId: targetMode === 'forward' ? targetForwardId : null,
      targetHost:
        targetMode === 'custom'
          ? targetHost.trim()
          : hasCustomNextHost
            ? customNextHopHost.trim()
            : '',
      targetPort: targetMode === 'custom' ? Number(targetPortText) : 0,
      targetHostCustom: targetMode === 'custom' ? false : hasCustomNextHost,
      externalLink: targetMode === 'custom' ? resolvedExternalLink : '',
      ...(serializedXhttpSub !== undefined ? { xhttpSubConfig: serializedXhttpSub } : {}),
      subRemark: subRemark.trim(),
      remark: remark.trim(),
      clientId: clientId > 0 ? clientId : null,
      totalBytes,
      expiryTime,
      enable,
      forceDirectSub,
    };

    setSubmitting(true);
    try {
      const url = isEdit
        ? `/panel/api/forwards/update/${editingForward!.id}`
        : '/panel/api/forwards/add';
      const msg = await HttpUtil.post(url, payload);
      if (!msg?.success) return;
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: keys.forwards.root() }),
        queryClient.invalidateQueries({ queryKey: keys.nodes.root() }),
      ]);
      if (msg.obj) {
        const parsed = parseMsg(msg, ForwardSchema, 'forwards/save');
        if (parsed.obj) onSaved?.(parsed.obj);
      }
      onOpenChange(false);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <SideDrawer
      open={open}
      onOpenChange={onOpenChange}
      title={
        isEdit
          ? `编辑${isExternalRelay ? '前置转发' : '中转端口'} · :${editingForward?.listenPort}`
          : isExternalRelay
            ? '新建前置转发规则'
            : '新建中转转发端口'
      }
      description={
        isExternalRelay
          ? '登记自定义前置机上的转发端口与目标，用于多跳嵌套编排与订阅入口生成；主控不会向该前置机下发任何配置。'
          : '在中转节点生成 Xray tunnel 入站并保护直连出站，自动同步至关联用户的订阅链接。'
      }
      footer={
        <>
          <Button variant="secondary" type="button" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button type="submit" form="xmb-forward-form" disabled={submitting}>
            {submitting
              ? '正在保存…'
              : isEdit
                ? '保存变更'
                : isExternalRelay
                  ? '保存前置转发'
                  : '创建并热更新'}
          </Button>
        </>
      }
    >
      <form id="xmb-forward-form" onSubmit={handleSubmit} className="space-y-4">
        <div className="space-y-1.5">
          <label htmlFor="fwd-relay-node" className="block text-xs font-medium text-[color:var(--xmb-text)]">
            中转入口节点
          </label>
          <NativeSelect
            id="fwd-relay-node"
            value={String(relayNodeId)}
            onChange={(e) => setRelayNodeId(Number(e.target.value))}
          >
            <option value="0" disabled>
              请选择中转或前置节点
            </option>
            {sortedRelayNodes.map((n) => (
              <option key={n.id} value={n.id}>
                {n.mode === 'external' ? `[前置机] ${n.name}` : n.name} ({n.publicHost || n.address || '本机'})
              </option>
            ))}
          </NativeSelect>
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="space-y-1.5">
            <label htmlFor="fwd-listen-port" className="block text-xs font-medium text-[color:var(--xmb-text)]">
              {isExternalRelay
                ? '前置机已配监听端口（必填） *'
                : '中转监听端口（留空自动分配）'}
            </label>
            <Input
              id="fwd-listen-port"
              type="number"
              min={isExternalRelay ? 1 : 0}
              max={65535}
              value={listenPortText}
              onChange={(e) => setListenPortText(e.target.value)}
              placeholder={isExternalRelay ? '必填，例如 10001' : '留空自动分配 30000+'}
            />
          </div>

          <div className="space-y-1.5">
            <label htmlFor="fwd-network" className="block text-xs font-medium text-[color:var(--xmb-text)]">
              转发传输层协议
            </label>
            <NativeSelect
              id="fwd-network"
              value={network}
              onChange={(e) => setNetwork(e.target.value as 'tcp,udp' | 'tcp' | 'udp')}
            >
              <option value="tcp,udp">TCP + UDP（推荐）</option>
              <option value="tcp">仅 TCP</option>
              <option value="udp">仅 UDP</option>
            </NativeSelect>
          </div>
        </div>

        <div className="space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-[color:var(--xmb-text)]">转发目标</span>
            <div className="xmb-inner inline-flex flex-wrap p-0.5 text-xs">
              <button
                type="button"
                onClick={() => setTargetMode('inbound')}
                className={`rounded-md px-2.5 py-1 cursor-pointer ${
                  targetMode === 'inbound'
                    ? 'bg-[color:var(--xmb-card-solid)] font-medium text-[color:var(--xmb-text)]'
                    : 'text-[color:var(--xmb-text-muted)]'
                }`}
              >
                关联节点入站
              </button>
              <button
                type="button"
                onClick={() => {
                  setTargetMode('forward');
                  if (targetForwardId <= 0 && selectableForwards.length > 0) {
                    setTargetForwardId(selectableForwards[0].id);
                  }
                }}
                className={`rounded-md px-2.5 py-1 cursor-pointer ${
                  targetMode === 'forward'
                    ? 'bg-[color:var(--xmb-card-solid)] font-medium text-[color:var(--xmb-text)]'
                    : 'text-[color:var(--xmb-text-muted)]'
                }`}
              >
                关联已有转发规则
              </button>
              <button
                type="button"
                onClick={() => setTargetMode('custom')}
                className={`rounded-md px-2.5 py-1 cursor-pointer ${
                  targetMode === 'custom'
                    ? 'bg-[color:var(--xmb-card-solid)] font-medium text-[color:var(--xmb-text)]'
                    : 'text-[color:var(--xmb-text-muted)]'
                }`}
              >
                自定义外部目标
              </button>
            </div>
          </div>

          {targetMode === 'inbound' ? (
            <div className="space-y-2">
              <NativeSelect
                aria-label="选择目标落地入站"
                value={String(targetInboundId)}
                onChange={(e) => setTargetInboundId(Number(e.target.value))}
              >
                <option value="0" disabled>
                  请选择目标节点入站
                </option>
                {selectableInbounds.map((ib) => {
                  const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localNodeId;
                  const ln = nodesById.get(nid);
                  return (
                    <option key={ib.id} value={ib.id}>
                      [{ln?.name || '主控'}] {ib.remark || ib.tag || `#${ib.id}`} (:{ib.port ?? 0} ·{' '}
                      {(ib.protocol || 'vless').toUpperCase()})
                    </option>
                  );
                })}
              </NativeSelect>

              {selectedInboundPreview ? (
                <InnerTile className="flex items-center justify-between px-3 py-2 text-xs">
                  <span className="text-[color:var(--xmb-text-muted)]">
                    自动解析目标（{selectedInboundPreview.nodeName} ·{' '}
                    {selectedInboundPreview.protocol}）
                  </span>
                  <code className="font-mono text-[color:var(--xmb-inbound)]">
                    {selectedInboundPreview.endpoint}
                  </code>
                </InnerTile>
              ) : null}
            </div>
          ) : targetMode === 'forward' ? (
            <div className="space-y-2">
              {isTargetForwardMissing ? (
                <InnerTile className="px-3 py-2 text-xs text-[color:var(--xmb-danger)]">
                  原关联的下一跳转发规则已被删除，请重新选择有效的目标转发规则。
                </InnerTile>
              ) : null}
              <NativeSelect
                aria-label="选择目标转发规则"
                value={
                  selectableForwards.some((f) => f.id === targetForwardId)
                    ? String(targetForwardId)
                    : '0'
                }
                onChange={(e) => setTargetForwardId(Number(e.target.value))}
              >
                <option value="0" disabled>
                  {selectableForwards.length === 0
                    ? '暂无可级联的其他节点转发规则（已自动过滤同节点与环形链路）'
                    : '请选择下一跳转发规则'}
                </option>
                {selectableForwards.map((f) => {
                  const rNode = nodesById.get(f.relayNodeId);
                  const rName = rNode?.name || f.relayNodeName || `#${f.relayNodeId}`;
                  const desc =
                    f.chainDisplay ||
                    `${rName} → ${f.landingNodeName || `${f.targetHost}:${f.targetPort}`}`;
                  return (
                    <option key={f.id} value={f.id}>
                      [{rName} :{f.listenPort}] {desc}
                      {f.remark ? ` (${f.remark})` : ''}
                    </option>
                  );
                })}
              </NativeSelect>

              {selectedForwardPreview ? (
                <InnerTile className="space-y-1 px-3 py-2 text-xs">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[color:var(--xmb-text-muted)]">
                      自动解析下一跳（{selectedForwardPreview.nextNodeName}）
                    </span>
                    <code className="font-mono text-[color:var(--xmb-forward)]">
                      {selectedForwardPreview.endpoint}
                    </code>
                  </div>
                  <div className="truncate text-[11px] text-[color:var(--xmb-text)]">
                    多跳链路：{selectedForwardPreview.fullChain}
                  </div>
                  {selectedForwardPreview.brokenReason ? (
                    <div className="text-[11px] text-[color:var(--xmb-warn)]">
                      注意：{selectedForwardPreview.brokenReason}
                    </div>
                  ) : null}
                </InnerTile>
              ) : null}
            </div>
          ) : (
                <div className="space-y-3">
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                    <div className="sm:col-span-2 space-y-1">
                      <label htmlFor="fwd-target-host" className="block text-[11px] text-[color:var(--xmb-text-muted)]">
                        目标域名或 IP
                      </label>
                      <Input
                        id="fwd-target-host"
                        value={targetHost}
                        onChange={(e) => setTargetHost(e.target.value)}
                        placeholder="jp1.example.com 或 198.51.100.10"
                      />
                    </div>
                    <div className="space-y-1">
                      <label htmlFor="fwd-target-port" className="block text-[11px] text-[color:var(--xmb-text-muted)]">
                        目标端口
                      </label>
                      <Input
                        id="fwd-target-port"
                        type="number"
                        min={1}
                        max={65535}
                        value={targetPortText}
                        onChange={(e) => setTargetPortText(e.target.value)}
                      />
                    </div>
                  </div>

                  <InnerTile className="space-y-3 p-3.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
                          外部目标代理连接（可选，写入订阅）
                        </div>
                        <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          导出订阅时仅将地址与端口替换为最前端中转入口，保留外部原有 UUID / 密码等全部凭据不变
                        </div>
                      </div>
                      <NativeSelect
                        aria-label="外部目标代理协议"
                        value={extProxy.mode}
                        onChange={(e) =>
                          setExtProxy((prev) => ({
                            ...prev,
                            mode: e.target.value as ExternalProxyFormMode,
                          }))
                        }
                        className="w-44"
                      >
                        <option value="none">不附带（不进订阅）</option>
                        <option value="shadowsocks">Shadowsocks 表单</option>
                        <option value="vless">VLESS 表单</option>
                        <option value="raw">原始分享链接</option>
                      </NativeSelect>
                    </div>

                    {extProxy.mode === 'shadowsocks' || extProxy.mode === 'vless' ? (
                      <div className="flex gap-1.5">
                        <Input
                          value={pasteImportText}
                          onChange={(e) => setPasteImportText(e.target.value)}
                          placeholder="可选：粘贴现成 ss:// 或 vless:// 链接一键回填下方参数"
                          className="font-mono text-xs"
                        />
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          onClick={() => handleImportExternalUri(pasteImportText)}
                        >
                          解析回填
                        </Button>
                      </div>
                    ) : null}

                    {extProxy.mode === 'shadowsocks' ? (
                      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                        <label className="block space-y-1">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            Shadowsocks 加密方式
                          </span>
                          <NativeSelect
                            value={extProxy.ssMethod}
                            onChange={(e) =>
                              setExtProxy((prev) => ({ ...prev, ssMethod: e.target.value }))
                            }
                          >
                            {EXTERNAL_SS_CIPHERS.map((c) => (
                              <option key={c} value={c}>
                                {c}
                              </option>
                            ))}
                          </NativeSelect>
                        </label>
                        <label className="block space-y-1">
                          <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                            Shadowsocks 密码 *
                          </span>
                          <Input
                            value={extProxy.ssPassword}
                            onChange={(e) =>
                              setExtProxy((prev) => ({ ...prev, ssPassword: e.target.value }))
                            }
                            placeholder="外部机器上的 SS 密码"
                            className="font-mono text-xs"
                          />
                        </label>
                      </div>
                    ) : null}

                    {extProxy.mode === 'vless' ? (
                      <div className="space-y-2.5">
                        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                          <label className="block space-y-1">
                            <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                              外部 VLESS UUID *
                            </span>
                            <Input
                              value={extProxy.vlessUuid}
                              onChange={(e) =>
                                setExtProxy((prev) => ({ ...prev, vlessUuid: e.target.value }))
                              }
                              placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
                              className="font-mono text-xs"
                            />
                          </label>
                          <label className="block space-y-1">
                            <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                              Flow 流控
                            </span>
                            <NativeSelect
                              value={extProxy.vlessFlow}
                              onChange={(e) =>
                                setExtProxy((prev) => ({ ...prev, vlessFlow: e.target.value }))
                              }
                            >
                              <option value="">无流控</option>
                              <option value="xtls-rprx-vision">xtls-rprx-vision</option>
                            </NativeSelect>
                          </label>
                        </div>

                        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                          <label className="block space-y-1">
                            <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                              传输层 (Network)
                            </span>
                            <NativeSelect
                              value={extProxy.network}
                              onChange={(e) =>
                                setExtProxy((prev) => ({
                                  ...prev,
                                  network: e.target.value as ExternalProxyFormState['network'],
                                }))
                              }
                            >
                              <option value="tcp">TCP</option>
                              <option value="ws">WebSocket (WS)</option>
                              <option value="xhttp">XHTTP</option>
                              <option value="grpc">gRPC</option>
                              <option value="httpupgrade">HTTPUpgrade</option>
                            </NativeSelect>
                          </label>
                          <label className="block space-y-1">
                            <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                              安全层 (Security)
                            </span>
                            <NativeSelect
                              value={extProxy.security}
                              onChange={(e) =>
                                setExtProxy((prev) => ({
                                  ...prev,
                                  security: e.target.value as ExternalProxyFormState['security'],
                                }))
                              }
                            >
                              <option value="none">None</option>
                              <option value="tls">TLS</option>
                              <option value="reality">REALITY</option>
                            </NativeSelect>
                          </label>
                        </div>

                        {extProxy.network === 'ws' ||
                        extProxy.network === 'httpupgrade' ||
                        extProxy.network === 'xhttp' ? (
                          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                Host 请求头
                              </span>
                              <Input
                                value={extProxy.transportHost}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({
                                    ...prev,
                                    transportHost: e.target.value,
                                  }))
                                }
                                placeholder="可选"
                                className="font-mono text-xs"
                              />
                            </label>
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                Path 路径
                              </span>
                              <Input
                                value={extProxy.transportPath}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({
                                    ...prev,
                                    transportPath: e.target.value,
                                  }))
                                }
                                placeholder="/"
                                className="font-mono text-xs"
                              />
                            </label>
                          </div>
                        ) : null}

                        {extProxy.network === 'grpc' ? (
                          <label className="block space-y-1">
                            <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                              gRPC ServiceName
                            </span>
                            <Input
                              value={extProxy.grpcServiceName}
                              onChange={(e) =>
                                setExtProxy((prev) => ({
                                  ...prev,
                                  grpcServiceName: e.target.value,
                                }))
                              }
                              className="font-mono text-xs"
                            />
                          </label>
                        ) : null}

                        {extProxy.security === 'tls' ? (
                          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                SNI 域名
                              </span>
                              <Input
                                value={extProxy.sni}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({ ...prev, sni: e.target.value }))
                                }
                                className="font-mono text-xs"
                              />
                            </label>
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                uTLS 指纹
                              </span>
                              <Input
                                value={extProxy.fingerprint}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({ ...prev, fingerprint: e.target.value }))
                                }
                                placeholder="chrome"
                                className="font-mono text-xs"
                              />
                            </label>
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                ALPN
                              </span>
                              <Input
                                value={extProxy.alpn}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({ ...prev, alpn: e.target.value }))
                                }
                                placeholder="h2,http/1.1"
                                className="font-mono text-xs"
                              />
                            </label>
                          </div>
                        ) : null}

                        {extProxy.security === 'reality' ? (
                          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                            <label className="block space-y-1 sm:col-span-2">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                REALITY PublicKey (pbk) *
                              </span>
                              <Input
                                value={extProxy.realityPublicKey}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({
                                    ...prev,
                                    realityPublicKey: e.target.value,
                                  }))
                                }
                                className="font-mono text-xs"
                              />
                            </label>
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                SNI (ServerName)
                              </span>
                              <Input
                                value={extProxy.sni}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({ ...prev, sni: e.target.value }))
                                }
                                placeholder="www.example.com"
                                className="font-mono text-xs"
                              />
                            </label>
                            <label className="block space-y-1">
                              <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                                ShortId (sid)
                              </span>
                              <Input
                                value={extProxy.realityShortId}
                                onChange={(e) =>
                                  setExtProxy((prev) => ({
                                    ...prev,
                                    realityShortId: e.target.value,
                                  }))
                                }
                                className="font-mono text-xs"
                              />
                            </label>
                          </div>
                        ) : null}
                      </div>
                    ) : null}

                    {extProxy.mode === 'raw' ? (
                      <label className="block space-y-1">
                        <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                          外部节点原始分享链接（ss://、vless://、trojan://、vmess://、hysteria2://）
                        </span>
                        <Textarea
                          rows={3}
                          value={extProxy.rawUri}
                          onChange={(e) => {
                            const nextVal = e.target.value;
                            setExtProxy((prev) => ({ ...prev, rawUri: nextVal }));
                            const parsed = parseExternalProxyUriToState(nextVal);
                            if (parsed) {
                              if (!targetHost.trim() && parsed.host) setTargetHost(parsed.host);
                              if (parsed.port > 0) setTargetPortText(String(parsed.port));
                            }
                          }}
                          placeholder="vless://uuid@host:port?...#remark 或 ss://..."
                          className="font-mono text-xs"
                        />
                      </label>
                    ) : null}
                  </InnerTile>
                </div>
          )}
          {(targetMode === 'inbound' || targetMode === 'forward') ? (
            <div className="space-y-1">
              <div className="flex items-center justify-between">
                <label
                  htmlFor="fwd-custom-next-host"
                  className="text-[11px] text-[color:var(--xmb-text-muted)]"
                >
                  自定义下一跳连接地址（可选，例如内网互通 IP；留空自动跟随目标节点对外地址）
                </label>
                {customNextHopHost ? (
                  <button
                    type="button"
                    onClick={() => setCustomNextHopHost('')}
                    className="text-[11px] text-[color:var(--xmb-inbound)] hover:underline cursor-pointer"
                  >
                    恢复自动解析
                  </button>
                ) : null}
              </div>
              <Input
                id="fwd-custom-next-host"
                value={customNextHopHost}
                onChange={(e) => setCustomNextHopHost(e.target.value)}
                placeholder="留空则自动使用上方解析地址；填写后不会被目标节点对外地址变更覆盖"
                className="font-mono text-xs"
              />
            </div>
          ) : null}
        </div>

        {showXhttpSubSection ? (
          <ForwardXhttpSubSection
            draft={xhttpSubDraft}
            onChange={setXhttpSubDraft}
            onAutoFillFromTarget={() => {
              void handleAutoFillXhttpFromTarget();
            }}
            autoFillLoading={xhttpAutoFillLoading}
            canAutoFillFromTarget={canAutoFillXhttp}
            relayHostHint={
              selectedRelayNode?.publicHost ||
              selectedRelayNode?.address ||
              selectedRelayNode?.remoteIp ||
              ''
            }
            relayPortHint={listenPortText.trim()}
          />
        ) : null}

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="space-y-1.5">
            <label htmlFor="fwd-client-id" className="block text-xs font-medium text-[color:var(--xmb-text)]">
              归属用户（订阅可见范围）
            </label>
            <NativeSelect
              id="fwd-client-id"
              value={String(clientId)}
              onChange={(e) => setClientId(Number(e.target.value))}
            >
              <option value="0">
                {targetMode === 'custom'
                  ? '全部启用用户（保持外部原凭据）'
                  : '共享（所有挂载该入站的用户）'}
              </option>
              {(clientsQuery.data ?? []).map((c) => (
                <option key={c.id} value={c.id}>
                  专属 · {c.email}
                </option>
              ))}
            </NativeSelect>
          </div>

          <div className="space-y-1.5">
            <label htmlFor="fwd-remark" className="block text-xs font-medium text-[color:var(--xmb-text)]">
              备注标签
            </label>
            <Input
              id="fwd-remark"
              value={remark}
              onChange={(e) => setRemark(e.target.value)}
              placeholder="例如：VIP 独享端口 / 新加坡独服"
            />
          </div>
        </div>

        <div className="space-y-1.5">
          <label htmlFor="fwd-sub-remark" className="block text-xs font-medium text-[color:var(--xmb-text)]">
            自定义订阅名称（可选）
          </label>
          <Input
            id="fwd-sub-remark"
            value={subRemark}
            onChange={(e) => setSubRemark(e.target.value)}
            placeholder="留空则自动拼接整条链路（如 前置A → 跳板 → 落地）；填写后以本项为入口时使用该名称"
          />
        </div>

        {!isExternalRelay ? (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1.5">
              <label htmlFor="fwd-quota-gb" className="block text-xs font-medium text-[color:var(--xmb-text)]">
                端口流量限额（GB，0 为不限）
              </label>
              <Input
                id="fwd-quota-gb"
                type="number"
                min={0}
                step="0.5"
                value={quotaGBText}
                onChange={(e) => setQuotaGBText(e.target.value)}
              />
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label htmlFor="fwd-expiry" className="block text-xs font-medium text-[color:var(--xmb-text)]">
                  到期时间
                </label>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    onClick={() =>
                      setExpiryInput(dayjs().add(30, 'day').format('YYYY-MM-DDTHH:mm'))
                    }
                    className="text-[11px] text-[color:var(--xmb-inbound)] hover:underline cursor-pointer"
                  >
                    +30 天
                  </button>
                  {expiryInput ? (
                    <button
                      type="button"
                      onClick={() => setExpiryInput('')}
                      className="text-[11px] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)] hover:underline cursor-pointer"
                    >
                      清空（永久）
                    </button>
                  ) : null}
                </div>
              </div>
              {expiryInput ? (
                <Input
                  id="fwd-expiry"
                  type="datetime-local"
                  value={expiryInput}
                  onChange={(e) => setExpiryInput(e.target.value)}
                />
              ) : (
                <button
                  id="fwd-expiry"
                  type="button"
                  onClick={() =>
                    setExpiryInput(dayjs().add(30, 'day').format('YYYY-MM-DDTHH:mm'))
                  }
                  className="flex h-9 w-full items-center justify-between rounded-[10px] border border-[color:var(--xmb-border)] bg-[color:var(--xmb-card-solid)] px-3 text-left text-xs text-[color:var(--xmb-text-muted)] hover:border-[color:var(--xmb-inbound)]/60 cursor-pointer"
                >
                  <span>永久有效（不过期）</span>
                  <span className="text-[11px] text-[color:var(--xmb-inbound)]">点击指定时间</span>
                </button>
              )}
            </div>
          </div>
        ) : null}

        <InnerTile className="flex items-center justify-between px-3.5 py-2.5">
          <div>
            <div className="text-xs font-medium text-[color:var(--xmb-text)]">
              在订阅中强制保留本项
            </div>
            <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
              作为多跳中转的中间跳时默认隐藏；开启后在用户订阅中同时导出本级转发入口链接
            </div>
          </div>
          <Switch
            checked={forceDirectSub}
            aria-label="在订阅中强制保留本转发"
            onCheckedChange={setForceDirectSub}
          />
        </InnerTile>

        <InnerTile className="flex items-center justify-between px-3.5 py-2.5">
          <div>
            <div className="text-xs font-medium text-[color:var(--xmb-text)]">
              {isExternalRelay ? '在订阅与节点图中启用此转发' : '立即启用此转发端口'}
            </div>
            <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
              {isExternalRelay
                ? '停用后将从用户订阅导出中暂时移除以该前置端口为入口的链路'
                : '开启后自动下发至中转节点并纳入防火墙自动放行与 30s 线路探测'}
            </div>
          </div>
          <Switch
            checked={enable}
            aria-label="立即启用转发端口"
            onCheckedChange={setEnable}
          />
        </InnerTile>
      </form>
    </SideDrawer>
  );
}
