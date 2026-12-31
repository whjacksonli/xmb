import { useEffect, useMemo, useRef, useState } from 'react';
import { Plus, RefreshCw, Trash2 } from 'lucide-react';
import { SideDrawer } from '@/components/ui/drawer';
import { Button } from '@/components/ui/button';
import { Input, Textarea } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import type { ExternalLinkInput } from '@/hooks/useClients';
import {
  hasForbiddenClientChars,
  type ClientHydrate,
  type ClientRecord,
  type InboundOption,
} from '@/schemas/client';
import { RandomUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';

const ONE_GB = 1024 * 1024 * 1024;
const DEFAULT_VISION_FLOW = 'xtls-rprx-vision';

export type FlowPreset = 'auto_tcp' | 'all_capable' | 'none' | 'custom';

function isVlessInbound(ib: InboundOption | undefined): boolean {
  return (ib?.protocol || '').toLowerCase() === 'vless';
}

function isFlowCapableInbound(ib: InboundOption | undefined): boolean {
  if (!ib) return false;
  if (typeof ib.tlsFlowCapable === 'boolean') return ib.tlsFlowCapable;
  if (!isVlessInbound(ib)) return false;
  const net = (ib.network || '').toLowerCase();
  const sec = (ib.security || '').toLowerCase();
  return net === 'tcp' && (sec === 'reality' || sec === 'tls');
}

function isTcpInbound(ib: InboundOption | undefined): boolean {
  if (!ib) return false;
  return (ib.network || 'tcp').toLowerCase() === 'tcp';
}

function formatInboundBadge(ib: InboundOption): string {
  const protoRaw = (ib.protocol || '').toLowerCase();
  const proto =
    protoRaw === 'shadowsocks'
      ? 'SS'
      : protoRaw === 'hysteria'
        ? 'HY2'
        : protoRaw.toUpperCase();
  const net = (ib.network || '').trim().toUpperCase();
  if (protoRaw === 'vless' && net) {
    return `${proto}·${net}`;
  }
  return proto;
}

function flowForInboundByPreset(
  ib: InboundOption | undefined,
  preset: Exclude<FlowPreset, 'custom'>,
  visionVariant: string,
): string {
  if (!isFlowCapableInbound(ib)) return '';
  if (preset === 'none') return '';
  if (preset === 'all_capable') return visionVariant;
  return isTcpInbound(ib) ? visionVariant : '';
}

function detectFlowPreset(
  baseFlow: string,
  selectedIds: ReadonlyArray<number>,
  flows: Record<number, string>,
  inboundsById: ReadonlyMap<number, InboundOption>,
): FlowPreset {
  const selectedCapable = selectedIds
    .map((id) => inboundsById.get(id))
    .filter((ib): ib is InboundOption => isFlowCapableInbound(ib));

  if (selectedCapable.length === 0) {
    return baseFlow.trim() !== '' ? 'auto_tcp' : 'none';
  }

  const allEmpty = selectedCapable.every((ib) => (flows[ib.id] ?? '').trim() === '');
  if (allEmpty) return 'none';

  const matchesAutoTcp = selectedCapable.every((ib) => {
    const wantVision = isTcpInbound(ib);
    const hasVision = (flows[ib.id] ?? '').trim() !== '';
    return wantVision === hasVision;
  });
  if (matchesAutoTcp) return 'auto_tcp';

  const allCapableEnabled = selectedCapable.every(
    (ib) => (flows[ib.id] ?? '').trim() !== '',
  );
  if (allCapableEnabled) return 'all_capable';

  return 'custom';
}

function resolveCanonicalFlow(
  preset: FlowPreset,
  selectedIds: ReadonlyArray<number>,
  flows: Record<number, string>,
  inboundsById: ReadonlyMap<number, InboundOption>,
  visionVariant: string,
): string {
  if (preset === 'none') return '';
  if (preset === 'auto_tcp' || preset === 'all_capable') return visionVariant;
  for (const id of selectedIds) {
    const ib = inboundsById.get(id);
    if (!isFlowCapableInbound(ib)) continue;
    const val = (flows[id] ?? '').trim();
    if (val !== '') return val;
  }
  return '';
}

function bytesToGBString(bytes: number | undefined): string {
  if (!bytes || bytes <= 0) return '0';
  return String(Math.round((bytes / ONE_GB) * 100) / 100);
}

function toLocalDateInput(ms: number | undefined): string {
  if (!ms || ms <= 0) return '';
  const d = new Date(ms);
  if (!Number.isFinite(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export interface UserSaveInput {
  isEdit: boolean;
  originalEmail: string;
  clientPayload: Record<string, unknown>;
  inboundIds: number[];
  attachIds: number[];
  detachIds: number[];
  createInboundFlows?: Record<number, string>;
  attachInboundFlows?: Record<number, string>;
  resolvedInboundFlows?: Record<number, string>;
  externalLinks: ExternalLinkInput[];
  externalLinksChanged: boolean;
}

export interface UserSaveResult {
  ok: boolean;
  clientUpdated?: boolean;
  currentEmail?: string;
  attachedIds?: number[];
  detachedIds?: number[];
  externalLinksSaved?: boolean;
}

interface EditBaseline {
  email: string;
  subId: string;
  uuid: string;
  flow: string;
  inboundFlows: Record<number, string>;
  hasServerInboundFlows: boolean;
  totalGBStr: string;
  expiryDateStr: string;
  reset: number;
  limitIp: number;
  comment: string;
  enable: boolean;
  inboundIds: number[];
  externalLinks: ExternalLinkInput[];
}

function normalizeExternalLinkRows(
  rows: ReadonlyArray<{ value: string; remark?: string }> | undefined,
): ExternalLinkInput[] {
  if (!rows) return [];
  return rows
    .map((row) => ({
      kind: 'link' as const,
      value: row.value.trim(),
      remark: (row.remark ?? '').trim(),
    }))
    .filter((row) => row.value !== '');
}

function areExternalLinksEqual(a: ExternalLinkInput[], b: ExternalLinkInput[]): boolean {
  if (a.length !== b.length) return false;
  return a.every(
    (item, idx) =>
      item.kind === b[idx].kind &&
      item.value === b[idx].value &&
      item.remark === b[idx].remark,
  );
}

export interface UserFormDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  mode: 'add' | 'edit';
  client: ClientRecord | null;
  hydrated: ClientHydrate | null;
  hydrating?: boolean;
  onRetryHydrate?: () => void;
  inbounds: InboundOption[];
  onSave: (input: UserSaveInput) => Promise<boolean | UserSaveResult>;
}

export function UserFormDrawer({
  open,
  onOpenChange,
  mode,
  client,
  hydrated,
  hydrating = false,
  onRetryHydrate,
  inbounds,
  onSave,
}: UserFormDrawerProps) {
  const isEdit = mode === 'edit' && client != null;
  const editBlocked = isEdit && hydrated == null;
  const { data: nodes = [] } = useNodesQuery();

  const nodeMap = useMemo(() => {
    const m = new Map<number, string>();
    for (const n of nodes) {
      m.set(n.id, n.name);
    }
    return m;
  }, [nodes]);

  const localMasterId = useMemo(
    () => nodes.find((n) => n.mode === 'local')?.id ?? 0,
    [nodes],
  );

  const inboundsById = useMemo(() => {
    const m = new Map<number, InboundOption>();
    for (const ib of inbounds) {
      m.set(ib.id, ib);
    }
    return m;
  }, [inbounds]);

  const [email, setEmail] = useState('');
  const [subId, setSubId] = useState('');
  const [uuid, setUuid] = useState('');
  const [password, setPassword] = useState('');
  const [flowPreset, setFlowPreset] = useState<FlowPreset>('auto_tcp');
  const [visionVariant, setVisionVariant] = useState(DEFAULT_VISION_FLOW);
  const [inboundFlows, setInboundFlows] = useState<Record<number, string>>({});
  const [flowTouched, setFlowTouched] = useState(false);
  const [totalGB, setTotalGB] = useState('0');
  const [expiryDateStr, setExpiryDateStr] = useState('');
  const [resetDays, setResetDays] = useState('0');
  const [limitIp, setLimitIp] = useState('0');
  const [comment, setComment] = useState('');
  const [enable, setEnable] = useState(true);
  const [selectedInboundIds, setSelectedInboundIds] = useState<number[]>([]);
  const [externalLinks, setExternalLinks] = useState<ExternalLinkInput[]>([]);
  const [newExtLinksText, setNewExtLinksText] = useState('');
  const [saving, setSaving] = useState(false);
  const initializedSessionRef = useRef<string | null>(null);
  const seededAddInboundsRef = useRef(false);
  const baselineRef = useRef<EditBaseline | null>(null);
  const expiryDirtyRef = useRef(false);

  const initialInboundIds = useMemo(
    () => hydrated?.inboundIds ?? [],
    [hydrated],
  );

  useEffect(() => {
    if (!open) {
      initializedSessionRef.current = null;
      seededAddInboundsRef.current = false;
      baselineRef.current = null;
      expiryDirtyRef.current = false;
      return;
    }
    if (isEdit) {
      if (!hydrated) {
        return;
      }
      const sessionKey = `edit:${hydrated.client.email || client?.email || ''}`;
      if (initializedSessionRef.current === sessionKey) {
        return;
      }
      initializedSessionRef.current = sessionKey;
      seededAddInboundsRef.current = false;
      expiryDirtyRef.current = false;

      const src = hydrated.client;
      const baseFlow = (src.flow || '').trim();
      const serverFlows = hydrated.inboundFlows;
      const hasServerInboundFlows = serverFlows !== undefined;
      const initialFlows: Record<number, string> = {};
      let detectedVariant =
        baseFlow && baseFlow !== DEFAULT_VISION_FLOW ? baseFlow : DEFAULT_VISION_FLOW;

      for (const id of initialInboundIds) {
        const ib = inboundsById.get(id);
        let f = '';
        if (hasServerInboundFlows) {
          f = (serverFlows[String(id)] ?? '').trim();
        } else if (!ib || isFlowCapableInbound(ib)) {
          f = baseFlow;
        }
        if (ib && !isFlowCapableInbound(ib)) {
          f = '';
        }
        initialFlows[id] = f;
        if (f && f !== DEFAULT_VISION_FLOW) {
          detectedVariant = f;
        }
      }

      const normExt = normalizeExternalLinkRows(hydrated.externalLinks);
      const totalGBStr = bytesToGBString(src.totalGB);
      const expStr = toLocalDateInput(src.expiryTime);
      const cleanReset = Math.max(0, Math.trunc(Number(src.reset) || 0));
      const cleanLimitIp = Math.max(0, Math.trunc(Number(src.limitIp) || 0));

      baselineRef.current = {
        email: (src.email || '').trim(),
        subId: (src.subId || '').trim(),
        uuid: (src.uuid || '').trim(),
        flow: baseFlow,
        inboundFlows: { ...initialFlows },
        hasServerInboundFlows,
        totalGBStr,
        expiryDateStr: expStr,
        reset: cleanReset,
        limitIp: cleanLimitIp,
        comment: src.comment ?? '',
        enable: src.enable ?? true,
        inboundIds: [...initialInboundIds],
        externalLinks: normExt,
      };

      setEmail(src.email || '');
      setSubId(src.subId || '');
      setUuid(src.uuid || '');
      setPassword(src.password || '');
      setVisionVariant(detectedVariant);
      setInboundFlows(initialFlows);
      setFlowPreset(detectFlowPreset(baseFlow, initialInboundIds, initialFlows, inboundsById));
      setFlowTouched(false);
      setTotalGB(totalGBStr);
      setExpiryDateStr(expStr);
      setResetDays(String(cleanReset));
      setLimitIp(String(cleanLimitIp));
      setComment(src.comment ?? '');
      setEnable(src.enable ?? true);
      setSelectedInboundIds(initialInboundIds);
      setExternalLinks(normExt.map((item) => ({ ...item })));
      setNewExtLinksText('');
      return;
    }

    if (initializedSessionRef.current === 'add') {
      if (!seededAddInboundsRef.current && inbounds.length > 0) {
        seededAddInboundsRef.current = true;
        const allIds = inbounds.map((ib) => ib.id);
        setSelectedInboundIds(allIds);
        const activePreset = flowPreset === 'custom' ? 'auto_tcp' : flowPreset;
        const seededFlows: Record<number, string> = {};
        for (const ib of inbounds) {
          seededFlows[ib.id] = flowForInboundByPreset(ib, activePreset, visionVariant);
        }
        setInboundFlows(seededFlows);
      }
      return;
    }
    initializedSessionRef.current = 'add';
    seededAddInboundsRef.current = inbounds.length > 0;
    baselineRef.current = null;
    expiryDirtyRef.current = false;

    const defaultFlows: Record<number, string> = {};
    for (const ib of inbounds) {
      defaultFlows[ib.id] = flowForInboundByPreset(ib, 'auto_tcp', DEFAULT_VISION_FLOW);
    }

    setEmail(`u-${RandomUtil.randomLowerAndNum(6)}`);
    setSubId(RandomUtil.randomLowerAndNum(16));
    setUuid(RandomUtil.randomUUID());
    setPassword(RandomUtil.randomShadowsocksPassword());
    setVisionVariant(DEFAULT_VISION_FLOW);
    setFlowPreset('auto_tcp');
    setInboundFlows(defaultFlows);
    setFlowTouched(false);
    setTotalGB('0');
    setExpiryDateStr('');
    setResetDays('0');
    setLimitIp('0');
    setComment('');
    setEnable(true);
    setSelectedInboundIds(inbounds.map((ib) => ib.id));
    setExternalLinks([]);
    setNewExtLinksText('');
  }, [open, isEdit, client, hydrated, initialInboundIds, inbounds, inboundsById, flowPreset, visionVariant]);

  const groupedInbounds = useMemo(() => {
    const groups = new Map<string, InboundOption[]>();
    for (const ib of inbounds) {
      const nid = ib.nodeId && ib.nodeId > 0 ? ib.nodeId : localMasterId;
      const nodeName = (nid && nodeMap.get(nid)) || '主控';
      const arr = groups.get(nodeName) ?? [];
      arr.push(ib);
      groups.set(nodeName, arr);
    }
    return Array.from(groups.entries());
  }, [inbounds, nodeMap, localMasterId]);

  const defaultFlowForNewAttachment = (ib: InboundOption | undefined): string => {
    if (!isFlowCapableInbound(ib)) return '';
    if (flowPreset === 'none') return '';
    if (flowPreset === 'all_capable') return visionVariant;
    return isTcpInbound(ib) ? visionVariant : '';
  };

  const toggleInbound = (id: number) => {
    const adding = !selectedInboundIds.includes(id);
    const nextSelected = adding
      ? [...selectedInboundIds, id]
      : selectedInboundIds.filter((x) => x !== id);
    setSelectedInboundIds(nextSelected);
    if (adding && inboundFlows[id] === undefined) {
      const ib = inboundsById.get(id);
      const nextFlows = {
        ...inboundFlows,
        [id]: defaultFlowForNewAttachment(ib),
      };
      setInboundFlows(nextFlows);
    }
  };

  const selectAllInbounds = () => {
    const allIds = inbounds.map((ib) => ib.id);
    const nextFlows = { ...inboundFlows };
    for (const ib of inbounds) {
      if (nextFlows[ib.id] === undefined) {
        nextFlows[ib.id] = defaultFlowForNewAttachment(ib);
      }
    }
    setSelectedInboundIds(allIds);
    setInboundFlows(nextFlows);
  };

  const applyPresetSelection = (nextPreset: Exclude<FlowPreset, 'custom'>) => {
    const nextFlows: Record<number, string> = { ...inboundFlows };
    for (const ib of inbounds) {
      nextFlows[ib.id] = flowForInboundByPreset(ib, nextPreset, visionVariant);
    }
    setFlowPreset(nextPreset);
    setInboundFlows(nextFlows);
    setFlowTouched(true);
  };

  const toggleInboundFlow = (id: number) => {
    const ib = inboundsById.get(id);
    if (!isFlowCapableInbound(ib)) return;
    const current = (inboundFlows[id] ?? '').trim();
    const nextVal = current !== '' ? '' : visionVariant;
    const nextFlows = {
      ...inboundFlows,
      [id]: nextVal,
    };
    setInboundFlows(nextFlows);
    setFlowTouched(true);
    const effectiveBase =
      nextVal !== ''
        ? visionVariant
        : resolveCanonicalFlow('custom', selectedInboundIds, nextFlows, inboundsById, visionVariant);
    setFlowPreset(detectFlowPreset(effectiveBase, selectedInboundIds, nextFlows, inboundsById));
  };

  const appendNewExternalLinks = () => {
    const lines = newExtLinksText
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter((l) => l !== '' && !l.startsWith('#'));
    if (lines.length === 0) return;
    const invalid = lines.find((l) => !/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(l));
    if (invalid) {
      getMessage().error(`无效的分享链接格式: ${invalid}`);
      return;
    }
    setExternalLinks((prev) => [
      ...prev,
      ...lines.map((val) => ({ kind: 'link' as const, value: val, remark: '' })),
    ]);
    setNewExtLinksText('');
  };

  const handleSubmit = async () => {
    if (isEdit && (!hydrated || !baselineRef.current)) {
      return;
    }
    const cleanEmail = email.trim();
    if (!cleanEmail || hasForbiddenClientChars(cleanEmail)) {
      getMessage().error('用户标识不能为空，且不能包含空格或斜杠');
      return;
    }

    const cleanedExtLinks = normalizeExternalLinkRows(externalLinks);
    if (newExtLinksText.trim()) {
      const extraLines = newExtLinksText
        .split(/\r?\n/)
        .map((l) => l.trim())
        .filter((l) => l !== '' && !l.startsWith('#'));
      const bad = extraLines.find((l) => !/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(l));
      if (bad) {
        getMessage().error(`无效的分享链接格式: ${bad}`);
        return;
      }
      for (const val of extraLines) {
        cleanedExtLinks.push({ kind: 'link', value: val, remark: '' });
      }
    }

    if (isEdit && baselineRef.current) {
      const base = baselineRef.current;
      const trimmedSub = subId.trim();
      if (hasForbiddenClientChars(trimmedSub)) {
        getMessage().error('订阅标识不能包含空格或斜杠');
        return;
      }
      const trimmedUuid = uuid.trim();
      if (trimmedUuid !== base.uuid && !trimmedUuid) {
        getMessage().error('UUID 不能为空');
        return;
      }

      const patch: Record<string, unknown> = {};
      if (cleanEmail !== base.email) {
        patch.email = cleanEmail;
      }
      if (trimmedSub !== base.subId) {
        patch.subId = trimmedSub;
      }
      if (trimmedUuid !== base.uuid) {
        patch.id = trimmedUuid;
      }
      if (totalGB.trim() !== base.totalGBStr) {
        const gbNum = Math.max(0, Number(totalGB) || 0);
        patch.totalGB = Math.round(gbNum * ONE_GB);
      }
      if (expiryDirtyRef.current || expiryDateStr !== base.expiryDateStr) {
        const expiryMs = expiryDateStr
          ? new Date(`${expiryDateStr}T23:59:59`).getTime()
          : 0;
        patch.expiryTime = Number.isFinite(expiryMs) && expiryMs > 0 ? expiryMs : 0;
      }
      const nextReset = Math.max(0, Math.trunc(Number(resetDays) || 0));
      if (nextReset !== base.reset) {
        patch.reset = nextReset;
      }
      const nextLimitIp = Math.max(0, Math.trunc(Number(limitIp) || 0));
      if (nextLimitIp !== base.limitIp) {
        patch.limitIp = nextLimitIp;
      }
      if (comment !== base.comment) {
        patch.comment = comment.trim();
      }
      if (enable !== base.enable) {
        patch.enable = enable;
      }

      const prevSet = new Set(base.inboundIds);
      const nextSet = new Set(selectedInboundIds);
      const attachIds = selectedInboundIds.filter((id) => !prevSet.has(id));
      const detachIds = base.inboundIds.filter((id) => !nextSet.has(id));
      const keptIds = selectedInboundIds.filter((id) => prevSet.has(id));

      const nextCanonicalFlow = flowTouched
        ? resolveCanonicalFlow(flowPreset, selectedInboundIds, inboundFlows, inboundsById, visionVariant)
        : base.flow;

      if (nextCanonicalFlow !== base.flow) {
        patch.flow = nextCanonicalFlow;
      }

      const changedKeptFlows: Record<number, string> = {};
      for (const id of keptIds) {
        const ib = inboundsById.get(id);
        if (!isFlowCapableInbound(ib)) continue;
        const nextFlow = (inboundFlows[id] ?? '').trim();
        const prevFlow = (base.inboundFlows[id] ?? '').trim();
        if (typeof patch.flow === 'string') {
          if (nextFlow !== patch.flow) {
            changedKeptFlows[id] = nextFlow;
          }
        } else if (flowTouched && nextFlow !== prevFlow) {
          changedKeptFlows[id] = nextFlow;
        }
      }
      if (Object.keys(changedKeptFlows).length > 0) {
        patch.inboundFlows = changedKeptFlows;
      }

      const effectiveAttachDefault =
        typeof patch.flow === 'string' ? patch.flow : base.flow;
      const attachInboundFlows: Record<number, string> = {};
      for (const id of attachIds) {
        const ib = inboundsById.get(id);
        if (!isFlowCapableInbound(ib)) continue;
        const nextFlow = (inboundFlows[id] ?? defaultFlowForNewAttachment(ib)).trim();
        if (nextFlow !== effectiveAttachDefault) {
          attachInboundFlows[id] = nextFlow;
        }
      }

      const externalLinksChanged = !areExternalLinksEqual(base.externalLinks, cleanedExtLinks);

      setSaving(true);
      try {
        const rawRes = await onSave({
          isEdit: true,
          originalEmail: base.email || client?.email || cleanEmail,
          clientPayload: patch,
          inboundIds: selectedInboundIds,
          attachIds,
          detachIds,
          ...(Object.keys(attachInboundFlows).length > 0 ? { attachInboundFlows } : {}),
          externalLinks: cleanedExtLinks,
          externalLinksChanged,
        });
        const res: UserSaveResult =
          typeof rawRes === 'boolean' ? { ok: rawRes } : rawRes;
        if (res.ok) {
          onOpenChange(false);
          return;
        }
        if (res.clientUpdated) {
          if (typeof patch.email === 'string') base.email = patch.email;
          if (typeof patch.subId === 'string') base.subId = patch.subId;
          if (typeof patch.id === 'string') base.uuid = patch.id;
          if (typeof patch.flow === 'string') {
            base.flow = patch.flow;
            for (const id of keptIds) {
              if (isFlowCapableInbound(inboundsById.get(id))) {
                base.inboundFlows[id] = patch.flow;
              }
            }
          }
          if (patch.inboundFlows && typeof patch.inboundFlows === 'object') {
            for (const [k, v] of Object.entries(patch.inboundFlows as Record<string, string>)) {
              base.inboundFlows[Number(k)] = v;
            }
          }
          if (typeof patch.flow === 'string' || patch.inboundFlows !== undefined) {
            setFlowTouched(false);
          }
          if (typeof patch.totalGB === 'number') base.totalGBStr = totalGB.trim();
          if (typeof patch.expiryTime === 'number') {
            base.expiryDateStr = expiryDateStr;
            expiryDirtyRef.current = false;
          }
          if (typeof patch.reset === 'number') base.reset = patch.reset;
          if (typeof patch.limitIp === 'number') base.limitIp = patch.limitIp;
          if (typeof patch.comment === 'string') {
            base.comment = patch.comment;
            setComment(patch.comment);
          }
          if (typeof patch.enable === 'boolean') base.enable = patch.enable;
        }
        if (res.attachedIds && res.attachedIds.length > 0) {
          base.inboundIds = Array.from(new Set([...base.inboundIds, ...res.attachedIds]));
          for (const id of res.attachedIds) {
            const ib = inboundsById.get(id);
            base.inboundFlows[id] = isFlowCapableInbound(ib)
              ? (inboundFlows[id] ?? defaultFlowForNewAttachment(ib)).trim()
              : '';
          }
        }
        if (res.detachedIds && res.detachedIds.length > 0) {
          const detSet = new Set(res.detachedIds);
          base.inboundIds = base.inboundIds.filter((id) => !detSet.has(id));
        }
        if (res.externalLinksSaved) {
          base.externalLinks = cleanedExtLinks.map((item) => ({ ...item }));
          setExternalLinks(cleanedExtLinks.map((item) => ({ ...item })));
          setNewExtLinksText('');
        }
      } finally {
        setSaving(false);
      }
      return;
    }

    const cleanSub = subId.trim() || RandomUtil.randomLowerAndNum(16);
    if (hasForbiddenClientChars(cleanSub)) {
      getMessage().error('订阅标识不能包含空格或斜杠');
      return;
    }
    const gbNum = Math.max(0, Number(totalGB) || 0);
    const totalBytes = Math.round(gbNum * ONE_GB);
    const expiryMs = expiryDateStr
      ? new Date(`${expiryDateStr}T23:59:59`).getTime()
      : 0;
    const trimmedPassword = password.trim() || RandomUtil.randomShadowsocksPassword();
    const canonicalCreateFlow = resolveCanonicalFlow(
      flowPreset,
      selectedInboundIds,
      inboundFlows,
      inboundsById,
      visionVariant,
    );
    const createInboundFlows: Record<number, string> = {};
    const resolvedInboundFlows: Record<number, string> = {};
    for (const id of selectedInboundIds) {
      const ib = inboundsById.get(id);
      const effective = isFlowCapableInbound(ib)
        ? (inboundFlows[id] ?? defaultFlowForNewAttachment(ib)).trim()
        : '';
      resolvedInboundFlows[id] = effective;
      if (isFlowCapableInbound(ib) && effective !== canonicalCreateFlow) {
        createInboundFlows[id] = effective;
      }
    }

    const clientPayload: Record<string, unknown> = {
      email: cleanEmail,
      id: uuid.trim() || RandomUtil.randomUUID(),
      password: trimmedPassword,
      auth: trimmedPassword.slice(0, 16) || RandomUtil.randomLowerAndNum(12),
      flow: canonicalCreateFlow,
      security: 'auto',
      subId: cleanSub,
      totalGB: totalBytes,
      expiryTime: Number.isFinite(expiryMs) && expiryMs > 0 ? expiryMs : 0,
      reset: Math.max(0, Math.trunc(Number(resetDays) || 0)),
      limitIp: Math.max(0, Math.trunc(Number(limitIp) || 0)),
      comment: comment.trim(),
      enable,
    };

    setSaving(true);
    try {
      const rawRes = await onSave({
        isEdit: false,
        originalEmail: cleanEmail,
        clientPayload,
        inboundIds: selectedInboundIds,
        attachIds: [],
        detachIds: [],
        ...(Object.keys(createInboundFlows).length > 0 ? { createInboundFlows } : {}),
        resolvedInboundFlows,
        externalLinks: cleanedExtLinks,
        externalLinksChanged: cleanedExtLinks.length > 0,
      });
      const ok = typeof rawRes === 'boolean' ? rawRes : rawRes.ok;
      if (ok) onOpenChange(false);
    } finally {
      setSaving(false);
    }
  };

  return (
    <SideDrawer
      open={open}
      onOpenChange={onOpenChange}
      title={isEdit ? `编辑用户 · ${client?.email ?? ''}` : '新增全局订阅用户'}
      description="单个用户自动持有统一 UUID、密码与订阅 ID，勾选任意节点的入站即可一键下发并聚合成一条订阅。"
      widthClassName="max-w-xl"
      footer={
        <>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button disabled={saving || editBlocked} onClick={handleSubmit}>
            {saving ? '正在保存…' : isEdit ? '保存用户' : '创建用户'}
          </Button>
        </>
      }
    >
      {editBlocked ? (
        <div className="xmb-inner space-y-3 p-4 text-center">
          {hydrating ? (
            <p className="text-xs text-[color:var(--xmb-text-muted)]">
              正在读取用户完整凭证与外链详情…
            </p>
          ) : (
            <>
              <p className="text-xs text-[color:var(--xmb-danger)]">
                无法读取该用户的完整详情，为防止覆盖原凭证或清空外部链接，已禁止编辑。
              </p>
              {onRetryHydrate ? (
                <div className="flex justify-center">
                  <Button type="button" size="sm" variant="secondary" onClick={onRetryHydrate}>
                    <RefreshCw className="h-3.5 w-3.5" />
                    重试读取
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </div>
      ) : (
      <div className="space-y-4">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              用户标识 (Email) *
            </span>
            <Input
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder="alice"
            />
          </label>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              订阅后缀 SubID
            </span>
            <div className="flex gap-1.5">
              <Input
                value={subId}
                onChange={(e) => setSubId(e.target.value)}
                className="font-mono text-xs"
              />
              <Button
                type="button"
                variant="secondary"
                size="icon"
                aria-label="随机生成订阅ID"
                onClick={() => setSubId(RandomUtil.randomLowerAndNum(16))}
              >
                <RefreshCw className="h-3.5 w-3.5" />
              </Button>
            </div>
          </label>
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              UUID（VLESS / VMess）
            </span>
            <div className="flex gap-1.5">
              <Input
                value={uuid}
                onChange={(e) => setUuid(e.target.value)}
                className="font-mono text-xs"
              />
              <Button
                type="button"
                variant="secondary"
                size="icon"
                aria-label="随机生成UUID"
                onClick={() => setUuid(RandomUtil.randomUUID())}
              >
                <RefreshCw className="h-3.5 w-3.5" />
              </Button>
            </div>
          </label>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              VLESS Flow 流控策略
            </span>
            <NativeSelect
              aria-label="VLESS Flow 流控策略"
              value={flowPreset}
              onChange={(e) => {
                const val = e.target.value as FlowPreset;
                if (val !== 'custom') {
                  applyPresetSelection(val);
                }
              }}
            >
              <option value="auto_tcp">
                自动适配（TCP 启用 Vision，XHTTP / WS / gRPC 无流控）
              </option>
              <option value="all_capable">
                全部支持流控入站启用 Vision（含 VLESS 加密 XHTTP）
              </option>
              <option value="none">全部无流控（所有入站关闭 Vision）</option>
              {flowPreset === 'custom' ? (
                <option value="custom">按入站独立设置（在下方挂载列表中切换）</option>
              ) : null}
            </NativeSelect>
          </label>
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">
              总流量限额（GB，0 为不限）
            </span>
            <Input
              type="number"
              min={0}
              step="0.1"
              value={totalGB}
              onChange={(e) => setTotalGB(e.target.value)}
              className="tabular-nums"
            />
          </label>

          <div className="space-y-1">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs text-[color:var(--xmb-text-muted)]">到期日期</span>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => {
                    expiryDirtyRef.current = true;
                    const next = new Date(Date.now() + 30 * 86400 * 1000);
                    setExpiryDateStr(toLocalDateInput(next.getTime()));
                  }}
                  className="text-[11px] text-[color:var(--xmb-inbound)] hover:underline cursor-pointer"
                >
                  +30 天
                </button>
                {expiryDateStr ? (
                  <button
                    type="button"
                    onClick={() => {
                      expiryDirtyRef.current = true;
                      setExpiryDateStr('');
                    }}
                    className="text-[11px] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)] hover:underline cursor-pointer"
                  >
                    清空（长期）
                  </button>
                ) : null}
              </div>
            </div>
            {expiryDateStr ? (
              <Input
                type="date"
                aria-label="到期日期"
                value={expiryDateStr}
                onChange={(e) => {
                  expiryDirtyRef.current = true;
                  setExpiryDateStr(e.target.value);
                }}
              />
            ) : (
              <button
                type="button"
                onClick={() => {
                  expiryDirtyRef.current = true;
                  const next = new Date(Date.now() + 30 * 86400 * 1000);
                  setExpiryDateStr(toLocalDateInput(next.getTime()));
                }}
                className="flex h-9 w-full items-center justify-between rounded-[10px] border border-[color:var(--xmb-border)] bg-[color:var(--xmb-card-solid)] px-3 text-left text-xs text-[color:var(--xmb-text-muted)] hover:border-[color:var(--xmb-inbound)]/60 cursor-pointer"
              >
                <span>长期有效（不过期）</span>
                <span className="text-[11px] text-[color:var(--xmb-inbound)]">点击指定日期</span>
              </button>
            )}
          </div>

          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">
              自动重置周期（天，0 不重置）
            </span>
            <Input
              type="number"
              min={0}
              value={resetDays}
              onChange={(e) => setResetDays(e.target.value)}
              className="tabular-nums"
            />
          </label>

          <label className="block space-y-1">
            <span className="text-xs text-[color:var(--xmb-text-muted)]">
              同时在线 IP 上限（0 不限）
            </span>
            <Input
              type="number"
              min={0}
              value={limitIp}
              onChange={(e) => setLimitIp(e.target.value)}
              className="tabular-nums"
            />
          </label>
        </div>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">备注</span>
          <Input
            value={comment}
            onChange={(e) => setComment(e.target.value)}
            placeholder="可选备注信息"
          />
        </label>

        <div className="xmb-inner space-y-2.5 p-3.5">
          <div className="flex items-center justify-between gap-2">
            <div>
              <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
                挂载节点入站（已选 {selectedInboundIds.length}/{inbounds.length}）
              </div>
              <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                TCP 与 XHTTP 可同时挂载；支持流控的入站可点击右侧标签单独切换 Vision / 无流控
              </div>
            </div>
            <div className="flex shrink-0 gap-2 text-xs">
              <button
                type="button"
                onClick={selectAllInbounds}
                className="text-[color:var(--xmb-inbound)] hover:underline cursor-pointer"
              >
                全选
              </button>
              <button
                type="button"
                onClick={() => setSelectedInboundIds([])}
                className="text-[color:var(--xmb-text-muted)] hover:underline cursor-pointer"
              >
                清空
              </button>
            </div>
          </div>

          {groupedInbounds.length === 0 ? (
            <div className="py-3 text-center text-xs text-[color:var(--xmb-text-muted)]">
              暂无可用入站，可先直接创建用户，后续再前往「节点」新建入站并挂载
            </div>
          ) : (
            <div className="max-h-52 space-y-2.5 overflow-y-auto pr-1">
              {groupedInbounds.map(([nodeName, list]) => (
                <div key={nodeName} className="space-y-1">
                  <div className="text-[11px] font-medium text-[color:var(--xmb-text-muted)]">
                    {nodeName}
                  </div>
                  <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
                    {list.map((ib) => {
                      const checked = selectedInboundIds.includes(ib.id);
                      const flowCapable = isFlowCapableInbound(ib);
                      const vlessNoFlow = isVlessInbound(ib) && !flowCapable && Boolean(ib.network);
                      const effectiveFlow = flowCapable
                        ? (inboundFlows[ib.id] ?? defaultFlowForNewAttachment(ib)).trim()
                        : '';
                      const hasVision = effectiveFlow !== '';
                      return (
                        <label
                          key={ib.id}
                          className={`flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs cursor-pointer transition-colors ${
                            checked
                              ? 'border-[color:var(--xmb-inbound)]/50 bg-[color:var(--xmb-inbound)]/10'
                              : 'border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)]'
                          }`}
                        >
                          <input
                            type="checkbox"
                            checked={checked}
                            onChange={() => toggleInbound(ib.id)}
                            className="shrink-0 accent-[color:var(--xmb-inbound)]"
                          />
                          <span className="min-w-0 flex-1 truncate font-medium">
                            {ib.remark || ib.tag || `:${ib.port}`}
                          </span>
                          {checked && flowCapable ? (
                            <button
                              type="button"
                              aria-label={`切换 ${ib.remark || ib.tag || ib.id} 流控`}
                              title="点击单独切换此入站是否启用 Vision 流控"
                              onClick={(e) => {
                                e.preventDefault();
                                e.stopPropagation();
                                toggleInboundFlow(ib.id);
                              }}
                              className={`shrink-0 rounded px-1.5 py-0.5 text-[10px] font-medium leading-tight transition-colors cursor-pointer ${
                                hasVision
                                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                                  : 'border border-[color:var(--xmb-border)] bg-[color:var(--xmb-card-solid)] text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)]'
                              }`}
                            >
                              {hasVision ? 'Vision' : '无流控'}
                            </button>
                          ) : null}
                          {checked && vlessNoFlow ? (
                            <span
                              title="该传输方式无需 Vision 流控，已自动不启用流控"
                              className="shrink-0 rounded bg-[color:var(--xmb-card-inner)] px-1.5 py-0.5 text-[10px] leading-tight text-[color:var(--xmb-text-muted)]"
                            >
                              无流控
                            </span>
                          ) : null}
                          <span className="shrink-0 font-mono text-[11px] text-[color:var(--xmb-text-muted)]">
                            {formatInboundBadge(ib)} :{ib.port}
                          </span>
                        </label>
                      );
                    })}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        <div className="xmb-inner space-y-2.5 p-3.5">
          <div className="flex items-center justify-between">
            <div>
              <div className="text-xs font-semibold text-[color:var(--xmb-text)]">
                自定义外部节点链接（{externalLinks.length}）
              </div>
              <div className="text-[11px] text-[color:var(--xmb-text-muted)]">
                粘贴单条或多行 ss://、vless:// 等外部直连链接，将原样合并到该用户的订阅并在订阅预览中参与排序
              </div>
            </div>
          </div>

          {externalLinks.length > 0 ? (
            <div className="max-h-44 space-y-2 overflow-y-auto pr-1">
              {externalLinks.map((item, idx) => (
                <div
                  key={idx}
                  className="grid grid-cols-1 gap-1.5 rounded-lg border border-[color:var(--xmb-border-subtle)] bg-[color:var(--xmb-card)] p-2 sm:grid-cols-12"
                >
                  <Input
                    value={item.remark}
                    onChange={(e) => {
                      const val = e.target.value;
                      setExternalLinks((prev) =>
                        prev.map((r, i) => (i === idx ? { ...r, remark: val } : r)),
                      );
                    }}
                    placeholder="自定义订阅名（留空用原名）"
                    className="h-8 text-xs sm:col-span-4"
                  />
                  <div className="flex items-center gap-1.5 sm:col-span-8">
                    <Input
                      value={item.value}
                      onChange={(e) => {
                        const val = e.target.value;
                        setExternalLinks((prev) =>
                          prev.map((r, i) => (i === idx ? { ...r, value: val } : r)),
                        );
                      }}
                      placeholder="vless://... 或 ss://..."
                      className="h-8 font-mono text-xs"
                    />
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label={`删除外部链接 ${idx + 1}`}
                      onClick={() =>
                        setExternalLinks((prev) => prev.filter((_, i) => i !== idx))
                      }
                    >
                      <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          ) : null}

          <div className="space-y-1.5">
            <Textarea
              rows={2}
              value={newExtLinksText}
              onChange={(e) => setNewExtLinksText(e.target.value)}
              placeholder="粘贴一条或多行 ss://、vless://、trojan://、vmess:// 链接…"
              className="font-mono text-xs"
            />
            {newExtLinksText.trim() ? (
              <div className="flex justify-end">
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={appendNewExternalLinks}
                >
                  <Plus className="h-3.5 w-3.5" />
                  加入列表
                </Button>
              </div>
            ) : null}
          </div>
        </div>

        <div className="xmb-inner flex items-center justify-between px-3.5 py-2.5">
          <div>
            <div className="text-sm font-medium text-[color:var(--xmb-text)]">启用该用户</div>
            <div className="text-xs text-[color:var(--xmb-text-muted)]">停用后所有节点立即拒绝连接</div>
          </div>
          <Switch checked={enable} onCheckedChange={setEnable} aria-label="启用该用户" />
        </div>
      </div>
      )}
    </SideDrawer>
  );
}
