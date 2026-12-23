import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowDown,
  ArrowUp,
  CheckCircle2,
  Code2,
  GripVertical,
  Link2,
  Pencil,
  Play,
  Plus,
  Save,
  ShieldCheck,
  Sparkles,
  Trash2,
  XCircle,
} from 'lucide-react';
import type {
  NodeConfigTestResult,
  NodeOutboundTestResult,
  NodeXraySaveResult,
  NodeXraySetting,
} from '@/generated/zod';
import { parseOutboundLink } from '@/lib/xray/outbound-link-parser';
import {
  inspectSocksOutboundSettings,
  normalizeSocksOutboundRecord,
  summarizeSocksOutboundEndpoint,
} from '@/lib/xray/socks-outbound';
import { HttpUtil, RandomUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import { Button } from '@/components/ui/button';
import { Badge } from '@/components/ui/badge';
import { Input, Textarea } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Modal } from '@/components/ui/dialog';
import { GlassCard, InnerTile } from '@/components/xmb/GlassCard';
import { JsonEditor } from '@/components/xmb/JsonEditor';
import {
  NodeOutboundDrawer,
  OutboundLinkTextarea,
  type RawOutboundRecord,
} from './NodeOutboundDrawer';

export interface RawRoutingRule extends Record<string, unknown> {
  type?: string;
  outboundTag?: string;
  balancerTag?: string;
  domain?: string[];
  ip?: string[];
  port?: string;
  network?: string;
  protocol?: string[];
  inboundTag?: string[];
  ruleTag?: string;
  enabled?: boolean;
}

interface RoutingDoc extends Record<string, unknown> {
  domainStrategy?: string;
  rules?: RawRoutingRule[];
}

function parseOutbounds(raw: unknown): RawOutboundRecord[] {
  const fallback: RawOutboundRecord[] = [
    { protocol: 'freedom', tag: 'direct' },
    { protocol: 'blackhole', tag: 'blocked' },
  ];
  if (!raw) return fallback;
  try {
    const arr = (typeof raw === 'string' ? JSON.parse(raw) : raw) as unknown;
    if (!Array.isArray(arr) || arr.length === 0) return fallback;
    return arr.filter((x): x is RawOutboundRecord => Boolean(x && typeof x === 'object'));
  } catch {
    return fallback;
  }
}

function parseRouting(raw: unknown): RoutingDoc {
  const fallback: RoutingDoc = {
    domainStrategy: 'AsIs',
    rules: [{ type: 'field', ip: ['geoip:private'], outboundTag: 'blocked' }],
  };
  if (!raw) return fallback;
  try {
    const obj = (typeof raw === 'string' ? JSON.parse(raw) : raw) as RoutingDoc;
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return fallback;
    return {
      ...obj,
      domainStrategy: typeof obj.domainStrategy === 'string' ? obj.domainStrategy : 'AsIs',
      rules: Array.isArray(obj.rules) ? obj.rules : [],
    };
  } catch {
    return fallback;
  }
}

function parseDns(raw: unknown): Record<string, unknown> | null {
  if (!raw) return null;
  try {
    const obj = (typeof raw === 'string' ? JSON.parse(raw) : raw) as Record<string, unknown>;
    if (!obj || typeof obj !== 'object' || Array.isArray(obj) || Object.keys(obj).length === 0) {
      return null;
    }
    return obj;
  } catch {
    return null;
  }
}

function summarizeOutboundEndpoint(ob: RawOutboundRecord): string {
  const st = (ob.settings || {}) as Record<string, unknown>;
  if (ob.protocol === 'freedom') {
    const ds = typeof st.domainStrategy === 'string' ? st.domainStrategy : 'AsIs';
    return `本机直连 · ${ds}`;
  }
  if (ob.protocol === 'blackhole') {
    return '丢弃匹配连接';
  }
  if (ob.protocol === 'wireguard') {
    const peers = Array.isArray(st.peers) ? (st.peers as Array<Record<string, unknown>>) : [];
    const ep = typeof peers[0]?.endpoint === 'string' ? peers[0].endpoint : '';
    return ep || 'WireGuard 隧道';
  }
  if (ob.protocol === 'socks') {
    return summarizeSocksOutboundEndpoint(ob.settings);
  }
  const servers = Array.isArray(st.servers) ? (st.servers as Array<Record<string, unknown>>) : [];
  if (servers[0]?.address) {
    return `${String(servers[0].address)}:${String(servers[0].port ?? '')}`;
  }
  const vnext = Array.isArray(st.vnext) ? (st.vnext as Array<Record<string, unknown>>) : [];
  if (vnext[0]?.address) {
    return `${String(vnext[0].address)}:${String(vnext[0].port ?? '')}`;
  }
  if (typeof st.address === 'string' && st.address) {
    return `${st.address}:${String(st.port ?? '')}`;
  }
  return ob.protocol.toUpperCase();
}

function summarizeRuleMatchers(rule: RawRoutingRule): string[] {
  const chips: string[] = [];
  if (Array.isArray(rule.domain) && rule.domain.length > 0) {
    const head = rule.domain.slice(0, 3).join(', ');
    chips.push(
      `域名: ${head}${rule.domain.length > 3 ? ` 等 ${rule.domain.length} 项` : ''}`,
    );
  }
  if (Array.isArray(rule.ip) && rule.ip.length > 0) {
    const head = rule.ip.slice(0, 3).join(', ');
    chips.push(`IP: ${head}${rule.ip.length > 3 ? ` 等 ${rule.ip.length} 项` : ''}`);
  }
  if (Array.isArray(rule.protocol) && rule.protocol.length > 0) {
    chips.push(`协议: ${rule.protocol.join(', ')}`);
  }
  if (typeof rule.port === 'string' && rule.port.trim()) {
    chips.push(`端口: ${rule.port}`);
  }
  if (typeof rule.network === 'string' && rule.network.trim()) {
    chips.push(`网络: ${rule.network}`);
  }
  if (Array.isArray(rule.inboundTag) && rule.inboundTag.length > 0) {
    chips.push(`入站: ${rule.inboundTag.join(', ')}`);
  }
  if (chips.length === 0) {
    chips.push('全流量兜底匹配');
  }
  return chips;
}

function prepareOutboundsForWire(
  list: RawOutboundRecord[],
): { ok: true; outbounds: RawOutboundRecord[] } | { ok: false; error: string } {
  const normalizedList: RawOutboundRecord[] = [];
  for (const item of list) {
    const normalized = normalizeSocksOutboundRecord(item);
    if (!normalized.ok) {
      return { ok: false, error: normalized.error };
    }
    normalizedList.push(normalized.outbound);
  }
  return { ok: true, outbounds: normalizedList };
}

function splitTokens(text: string): string[] {
  return text
    .split(/[\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export interface NodeRoutingTabProps {
  nodeId: number;
  isLocalNode: boolean;
  onSynced: () => void;
}

export function NodeRoutingTab({ nodeId, isLocalNode, onSynced }: NodeRoutingTabProps) {
  const queryClient = useQueryClient();

  const settingQuery = useQuery({
    queryKey: ['nodes', 'xraySettings', nodeId],
    queryFn: async (): Promise<NodeXraySetting | null> => {
      const msg = await HttpUtil.get<NodeXraySetting>(
        `/panel/api/nodes/xraySettings/${nodeId}`,
        undefined,
        { silent: true },
      );
      if (!msg.success || !msg.obj) return null;
      return msg.obj;
    },
  });

  const [outbounds, setOutbounds] = useState<RawOutboundRecord[]>([
    { protocol: 'freedom', tag: 'direct' },
    { protocol: 'blackhole', tag: 'blocked' },
  ]);
  const [domainStrategy, setDomainStrategy] = useState('AsIs');
  const [rules, setRules] = useState<RawRoutingRule[]>([]);
  const [dnsObj, setDnsObj] = useState<Record<string, unknown> | null>(null);
  const [dirty, setDirty] = useState(false);

  const [editorMode, setEditorMode] = useState<'visual' | 'json'>('visual');
  const [advancedJson, setAdvancedJson] = useState('');

  const [outboundDrawerOpen, setOutboundDrawerOpen] = useState(false);
  const [editingOutbound, setEditingOutbound] = useState<RawOutboundRecord | null>(null);

  const [linkModalOpen, setLinkModalOpen] = useState(false);
  const [shareLinkInput, setShareLinkInput] = useState('');

  const [ruleModalOpen, setRuleModalOpen] = useState(false);
  const [editingRuleIdx, setEditingRuleIdx] = useState<number | null>(null);
  const [ruleTagName, setRuleTagName] = useState('');
  const [ruleOutboundTag, setRuleOutboundTag] = useState('direct');
  const [ruleDomains, setRuleDomains] = useState('');
  const [ruleIps, setRuleIps] = useState('');
  const [rulePort, setRulePort] = useState('');
  const [ruleNetwork, setRuleNetwork] = useState('');
  const [ruleProtocols, setRuleProtocols] = useState('');
  const [ruleInboundTags, setRuleInboundTags] = useState('');

  const [dragIndex, setDragIndex] = useState<number | null>(null);
  const [probeUrl, setProbeUrl] = useState('https://www.google.com/generate_204');
  const [probingTags, setProbingTags] = useState<Record<string, boolean>>({});
  const [probeResults, setProbeResults] = useState<Record<string, NodeOutboundTestResult>>({});

  const [testingConfig, setTestingConfig] = useState(false);
  const [configTestResult, setConfigTestResult] = useState<NodeConfigTestResult | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!settingQuery.data) return;
    const nextOutbounds = parseOutbounds(settingQuery.data.outbounds);
    const nextRouting = parseRouting(settingQuery.data.routing);
    const nextDns = parseDns(settingQuery.data.dns);
    setOutbounds(nextOutbounds);
    setDomainStrategy(nextRouting.domainStrategy || 'AsIs');
    setRules(nextRouting.rules || []);
    setDnsObj(nextDns);
    setDirty(false);
    setConfigTestResult(null);
    setAdvancedJson(
      JSON.stringify(
        {
          outbounds: nextOutbounds,
          routing: {
            domainStrategy: nextRouting.domainStrategy || 'AsIs',
            rules: nextRouting.rules || [],
          },
          ...(nextDns ? { dns: nextDns } : {}),
        },
        null,
        2,
      ),
    );
  }, [settingQuery.data]);

  const outboundTags = useMemo(() => outbounds.map((o) => o.tag), [outbounds]);

  const syncVisualToJsonString = (
    nextOb: RawOutboundRecord[],
    nextDs: string,
    nextRules: RawRoutingRule[],
    nextDns: Record<string, unknown> | null,
  ) => {
    return JSON.stringify(
      {
        outbounds: nextOb,
        routing: {
          domainStrategy: nextDs,
          rules: nextRules,
        },
        ...(nextDns ? { dns: nextDns } : {}),
      },
      null,
      2,
    );
  };

  const applyAdvancedJsonToState = (): {
    outbounds: RawOutboundRecord[];
    routing: RoutingDoc;
    dns: Record<string, unknown> | null;
  } | null => {
    try {
      const parsed = JSON.parse(advancedJson) as {
        outbounds?: unknown;
        routing?: unknown;
        dns?: unknown;
      };
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        getMessage().error('顶层 JSON 必须是包含 outbounds 与 routing 的对象');
        return null;
      }
      if (!Array.isArray(parsed.outbounds)) {
        getMessage().error('JSON 中 outbounds 必须是数组');
        return null;
      }
      const nextOb = parsed.outbounds as RawOutboundRecord[];
      const nextRouting = parseRouting(parsed.routing);
      const nextDns = parseDns(parsed.dns);
      setOutbounds(nextOb);
      setDomainStrategy(nextRouting.domainStrategy || 'AsIs');
      setRules(nextRouting.rules || []);
      setDnsObj(nextDns);
      return { outbounds: nextOb, routing: nextRouting, dns: nextDns };
    } catch (err) {
      getMessage().error(`JSON 语法错误: ${err instanceof Error ? err.message : String(err)}`);
      return null;
    }
  };

  const handleToggleEditorMode = (target: 'visual' | 'json') => {
    if (target === editorMode) return;
    if (target === 'json') {
      setAdvancedJson(syncVisualToJsonString(outbounds, domainStrategy, rules, dnsObj));
      setEditorMode('json');
      return;
    }
    const synced = applyAdvancedJsonToState();
    if (synced) {
      setEditorMode('visual');
    }
  };

  const handleSaveOutboundItem = (item: RawOutboundRecord, prevTag: string | null) => {
    setOutbounds((prev) => {
      const idx = prevTag ? prev.findIndex((o) => o.tag === prevTag) : -1;
      if (idx >= 0) {
        const copy = [...prev];
        copy[idx] = item;
        return copy;
      }
      return [...prev, item];
    });
    if (prevTag && prevTag !== item.tag) {
      setRules((prev) =>
        prev.map((r) => (r.outboundTag === prevTag ? { ...r, outboundTag: item.tag } : r)),
      );
    }
    setDirty(true);
  };

  const handleDeleteOutbound = (targetTag: string) => {
    if (targetTag === 'direct' || targetTag === 'blocked') return;
    setOutbounds((prev) => prev.filter((o) => o.tag !== targetTag));
    setRules((prev) =>
      prev.map((r) => (r.outboundTag === targetTag ? { ...r, outboundTag: 'direct' } : r)),
    );
    setDirty(true);
  };

  const handleImportShareLink = () => {
    const parsed = parseOutboundLink(shareLinkInput);
    if (!parsed) {
      getMessage().error('未能识别分享链接，请确认以 vless://、vmess://、trojan://、ss://、hy2:// 或 wireguard:// 开头');
      return;
    }
    let candidateTag =
      typeof parsed.tag === 'string' && parsed.tag.trim()
        ? parsed.tag.trim()
        : `${String(parsed.protocol || 'proxy')}-${RandomUtil.randomLowerAndNum(4)}`;
    if (outboundTags.includes(candidateTag) || candidateTag === 'api') {
      candidateTag = `${candidateTag}-${RandomUtil.randomLowerAndNum(3)}`;
    }
    const record: RawOutboundRecord = {
      ...(parsed as RawOutboundRecord),
      tag: candidateTag,
      protocol: String(parsed.protocol || 'vless'),
    };
    setOutbounds((prev) => [...prev, record]);
    setShareLinkInput('');
    setLinkModalOpen(false);
    setDirty(true);
    getMessage().success(`已导入出站「${candidateTag}」`);
  };

  const handleTestSingleOutbound = async (ob: RawOutboundRecord) => {
    const prepared = prepareOutboundsForWire(outbounds);
    if (!prepared.ok) {
      setProbeResults((prev) => ({ ...prev, [ob.tag]: { ok: false, error: prepared.error } }));
      getMessage().error(prepared.error);
      return;
    }
    const target = prepared.outbounds.find((item) => item.tag === ob.tag);
    if (!target) return;

    setProbingTags((prev) => ({ ...prev, [ob.tag]: true }));
    try {
      const msg = await HttpUtil.post<NodeOutboundTestResult>(
        `/panel/api/nodes/testOutbound/${nodeId}`,
        {
          outbound: target,
          allOutbounds: prepared.outbounds,
          url: probeUrl.trim() || 'https://www.google.com/generate_204',
          timeoutMs: 12000,
        },
        { silent: true },
      );
      if (msg.success && msg.obj) {
        setProbeResults((prev) => ({ ...prev, [ob.tag]: msg.obj! }));
        if (msg.obj.ok) {
          getMessage().success(`出站「${ob.tag}」连通 (${msg.obj.latencyMs || 1} ms)`);
        } else {
          getMessage().error(msg.obj.error || `出站「${ob.tag}」探测失败`);
        }
      } else {
        setProbeResults((prev) => ({
          ...prev,
          [ob.tag]: { ok: false, error: msg.msg || '节点探测请求失败' },
        }));
        getMessage().error(msg.msg || '节点探测请求失败');
      }
    } finally {
      setProbingTags((prev) => ({ ...prev, [ob.tag]: false }));
    }
  };

  const openRuleModal = (index: number | null) => {
    setEditingRuleIdx(index);
    if (index != null && rules[index]) {
      const r = rules[index];
      setRuleTagName(typeof r.ruleTag === 'string' ? r.ruleTag : '');
      setRuleOutboundTag(typeof r.outboundTag === 'string' ? r.outboundTag : 'direct');
      setRuleDomains(Array.isArray(r.domain) ? r.domain.join('\n') : '');
      setRuleIps(Array.isArray(r.ip) ? r.ip.join('\n') : '');
      setRulePort(typeof r.port === 'string' ? r.port : '');
      setRuleNetwork(typeof r.network === 'string' ? r.network : '');
      setRuleProtocols(Array.isArray(r.protocol) ? r.protocol.join(', ') : '');
      setRuleInboundTags(Array.isArray(r.inboundTag) ? r.inboundTag.join(', ') : '');
    } else {
      const preferredProxy =
        outbounds.find((o) => o.tag !== 'direct' && o.tag !== 'blocked')?.tag || 'direct';
      setRuleTagName('');
      setRuleOutboundTag(preferredProxy);
      setRuleDomains('');
      setRuleIps('');
      setRulePort('');
      setRuleNetwork('');
      setRuleProtocols('');
      setRuleInboundTags('');
    }
    setRuleModalOpen(true);
  };

  const handleSaveRuleModal = () => {
    const domains = splitTokens(ruleDomains);
    const ips = splitTokens(ruleIps);
    const protos = splitTokens(ruleProtocols);
    const inTags = splitTokens(ruleInboundTags);
    const cleanPort = rulePort.trim();
    const cleanNet = ruleNetwork.trim();

    if (
      domains.length === 0 &&
      ips.length === 0 &&
      protos.length === 0 &&
      inTags.length === 0 &&
      !cleanPort &&
      !cleanNet
    ) {
      getMessage().error('分流规则至少需要填写一项匹配条件（域名 / IP / 端口 / 协议 / 入站）');
      return;
    }

    const built: RawRoutingRule = {
      type: 'field',
      outboundTag: ruleOutboundTag || 'direct',
      enabled: editingRuleIdx != null ? (rules[editingRuleIdx]?.enabled ?? true) : true,
    };
    if (ruleTagName.trim()) built.ruleTag = ruleTagName.trim();
    if (domains.length > 0) built.domain = domains;
    if (ips.length > 0) built.ip = ips;
    if (cleanPort) built.port = cleanPort;
    if (cleanNet) built.network = cleanNet;
    if (protos.length > 0) built.protocol = protos;
    if (inTags.length > 0) built.inboundTag = inTags;

    setRules((prev) => {
      if (editingRuleIdx != null && prev[editingRuleIdx]) {
        const copy = [...prev];
        copy[editingRuleIdx] = built;
        return copy;
      }
      return [built, ...prev];
    });
    setDirty(true);
    setRuleModalOpen(false);
  };

  const moveRule = (from: number, to: number) => {
    if (to < 0 || to >= rules.length || from === to) return;
    setRules((prev) => {
      const next = [...prev];
      const [moved] = next.splice(from, 1);
      next.splice(to, 0, moved);
      return next;
    });
    setDirty(true);
  };

  const applyTemplate = (kind: 'ai-socks' | 'cn-direct' | 'block-ads' | 'block-private') => {
    if (kind === 'ai-socks') {
      const proxyTarget = outbounds.find(
        (o) => o.protocol === 'socks' || (o.tag !== 'direct' && o.tag !== 'blocked'),
      );
      if (!proxyTarget) {
        getMessage().info('请先在左侧新建一个 SOCKS5 或代理出站，再一键绑定 AI 域名分流');
        setEditingOutbound(null);
        setOutboundDrawerOpen(true);
        return;
      }
      const aiRule: RawRoutingRule = {
        type: 'field',
        ruleTag: 'AI 服务分流',
        domain: [
          'geosite:openai',
          'geosite:anthropic',
          'geosite:google-gemini',
          'domain:chatgpt.com',
          'domain:claude.ai',
          'domain:oaistatic.com',
        ],
        outboundTag: proxyTarget.tag,
        enabled: true,
      };
      setRules((prev) => [aiRule, ...prev]);
      setDirty(true);
      getMessage().success(`已置顶 AI 域名分流规则 → ${proxyTarget.tag}`);
      return;
    }

    if (kind === 'cn-direct') {
      setRules((prev) => [
        ...prev,
        {
          type: 'field',
          ruleTag: '国内域名与 IP 直连',
          domain: ['geosite:cn'],
          outboundTag: 'direct',
          enabled: true,
        },
        {
          type: 'field',
          ruleTag: '国内 IP 直连',
          ip: ['geoip:cn'],
          outboundTag: 'direct',
          enabled: true,
        },
      ]);
      setDirty(true);
      getMessage().success('已追加国内域名与 IP 直连规则');
      return;
    }

    if (kind === 'block-ads') {
      setRules((prev) => [
        {
          type: 'field',
          ruleTag: '广告域名拦截',
          domain: ['geosite:category-ads-all'],
          outboundTag: 'blocked',
          enabled: true,
        },
        ...prev,
      ]);
      setDirty(true);
      getMessage().success('已置顶广告域名拦截规则');
      return;
    }

    setRules((prev) => [
      ...prev,
      {
        type: 'field',
        ruleTag: '私有保留地址阻断',
        ip: ['geoip:private'],
        outboundTag: 'blocked',
        enabled: true,
      },
    ]);
    setDirty(true);
    getMessage().success('已添加私有 IP 阻断规则');
  };

  const buildCurrentPayload = () => {
    const current = editorMode === 'json'
      ? applyAdvancedJsonToState()
      : { outbounds, routing: { domainStrategy, rules }, dns: dnsObj };
    if (!current) return null;
    const prepared = prepareOutboundsForWire(current.outbounds);
    if (!prepared.ok) {
      getMessage().error(prepared.error);
      setConfigTestResult({ ok: false, output: prepared.error });
      return null;
    }
    return {
      outbounds: prepared.outbounds,
      routing: {
        domainStrategy: current.routing.domainStrategy || 'AsIs',
        rules: current.routing.rules || [],
      },
      ...(current.dns ? { dns: current.dns } : {}),
    };
  };

  const handleTestConfig = async () => {
    const payload = buildCurrentPayload();
    if (!payload) return;
    setTestingConfig(true);
    try {
      const msg = await HttpUtil.post<NodeConfigTestResult>(
        `/panel/api/nodes/testConfig/${nodeId}`,
        payload,
        { silent: true },
      );
      if (msg.success && msg.obj) {
        setConfigTestResult(msg.obj);
        if (msg.obj.ok) {
          getMessage().success(msg.obj.output || 'Xray 配置预检通过');
        } else {
          getMessage().error('Xray 配置预检发现错误');
        }
      } else {
        setConfigTestResult({ ok: false, output: msg.msg || '预检请求失败' });
      }
    } finally {
      setTestingConfig(false);
    }
  };

  const handleSaveAndSync = async () => {
    const payload = buildCurrentPayload();
    if (!payload) return;
    setSaving(true);
    try {
      const msg = await HttpUtil.post<NodeXraySaveResult>(
        `/panel/api/nodes/xraySettings/${nodeId}`,
        payload,
      );
      if (msg.success) {
        setDirty(false);
        setConfigTestResult(null);
        void queryClient.invalidateQueries({ queryKey: ['nodes', 'xraySettings', nodeId] });
        onSynced();
      }
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-4">
      <GlassCard className="flex flex-wrap items-center justify-between gap-3 p-3.5">
        <div className="flex flex-wrap items-center gap-2">
          <div className="flex items-center rounded-full bg-[color:var(--xmb-card-inner)] p-1">
            <button
              type="button"
              onClick={() => handleToggleEditorMode('visual')}
              className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                editorMode === 'visual'
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'text-[color:var(--xmb-text-muted)]'
              }`}
            >
              可视化编排
            </button>
            <button
              type="button"
              onClick={() => handleToggleEditorMode('json')}
              className={`flex items-center gap-1 rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                editorMode === 'json'
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'text-[color:var(--xmb-text-muted)]'
              }`}
            >
              <Code2 className="h-3.5 w-3.5" />
              JSON 高级模式
            </button>
          </div>

          {editorMode === 'visual' ? (
            <label className="flex items-center gap-2 text-xs text-[color:var(--xmb-text-muted)]">
              <span className="shrink-0">域名策略</span>
              <NativeSelect
                value={domainStrategy}
                onChange={(e) => {
                  setDomainStrategy(e.target.value);
                  setDirty(true);
                }}
                className="h-8 w-40 text-xs"
              >
                <option value="AsIs">AsIs（只匹配域名）</option>
                <option value="IPIfNonMatch">IPIfNonMatch（无匹配解析 IP）</option>
                <option value="IPOnDemand">IPOnDemand（按需解析 IP）</option>
              </NativeSelect>
            </label>
          ) : null}

          {dirty ? <Badge tone="amber">有未保存修改</Badge> : <Badge tone="green">已与存储一致</Badge>}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            disabled={testingConfig}
            onClick={handleTestConfig}
          >
            <ShieldCheck className="h-3.5 w-3.5" />
            {testingConfig ? '正在预检…' : 'Xray 预检 (-test)'}
          </Button>
          <Button size="sm" disabled={saving} onClick={handleSaveAndSync}>
            <Save className="h-3.5 w-3.5" />
            {saving ? '保存并下发中…' : isLocalNode ? '保存并应用本机' : '保存并下发节点'}
          </Button>
        </div>
      </GlassCard>

      {configTestResult ? (
        <GlassCard
          className={`flex items-start gap-2.5 p-3 text-xs ${
            configTestResult.ok
              ? 'border-[color:var(--xmb-success)]/40'
              : 'border-[color:var(--xmb-danger)]/50'
          }`}
        >
          {configTestResult.ok ? (
            <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-[color:var(--xmb-success)]" />
          ) : (
            <XCircle className="mt-0.5 h-4 w-4 shrink-0 text-[color:var(--xmb-danger)]" />
          )}
          <pre className="whitespace-pre-wrap break-all font-mono text-[color:var(--xmb-text)]">
            {configTestResult.output}
          </pre>
        </GlassCard>
      ) : null}

      {editorMode === 'json' ? (
        <GlassCard className="space-y-2.5 p-4">
          <div className="flex items-center justify-between text-xs text-[color:var(--xmb-text-muted)]">
            <span>
              直接编辑当前节点的 outbounds、routing 与可选 dns。保存时将自动补齐 direct/blocked 保底出站与系统前置路由。
            </span>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                try {
                  setAdvancedJson(JSON.stringify(JSON.parse(advancedJson), null, 2));
                } catch (err) {
                  getMessage().error(
                    `格式化失败: ${err instanceof Error ? err.message : String(err)}`,
                  );
                }
              }}
            >
              格式化 JSON
            </Button>
          </div>
          <JsonEditor
            value={advancedJson}
            onChange={(val) => {
              setAdvancedJson(val);
              setDirty(true);
            }}
            minHeight="420px"
          />
        </GlassCard>
      ) : (
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-12">
          <div className="space-y-3 lg:col-span-5">
            <GlassCard className="space-y-3 p-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
                    节点出站列表 ({outbounds.length})
                  </h3>
                  <p className="text-xs text-[color:var(--xmb-text-muted)]">
                    从本节点直接发起真实 HTTP 连通性与出口 IP 探测
                  </p>
                </div>
                <div className="flex items-center gap-1.5">
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => setLinkModalOpen(true)}
                  >
                    <Link2 className="h-3.5 w-3.5" />
                    导入链接
                  </Button>
                  <Button
                    size="sm"
                    onClick={() => {
                      setEditingOutbound(null);
                      setOutboundDrawerOpen(true);
                    }}
                  >
                    <Plus className="h-3.5 w-3.5" />
                    新建出站
                  </Button>
                </div>
              </div>

              <label className="block space-y-1">
                <span className="text-[11px] text-[color:var(--xmb-text-muted)]">
                  连通性探测目标 URL
                </span>
                <Input
                  value={probeUrl}
                  onChange={(e) => setProbeUrl(e.target.value)}
                  className="h-8 font-mono text-xs"
                />
              </label>

              <div className="space-y-2.5">
                {outbounds.map((ob, idx) => {
                  const isProtected = ob.tag === 'direct' || ob.tag === 'blocked';
                  const canProbe =
                    ob.protocol !== 'blackhole' &&
                    ob.protocol !== 'loopback' &&
                    ob.protocol !== 'dns';
                  const isComplexLegacySocks =
                    ob.protocol === 'socks' &&
                    inspectSocksOutboundSettings(ob.settings).kind === 'legacy_complex';
                  const probing = Boolean(probingTags[ob.tag]);
                  const probeRes = probeResults[ob.tag];

                  return (
                    <InnerTile key={ob.tag} className="space-y-2 p-3">
                      <div className="flex items-start justify-between gap-2">
                        <div className="min-w-0 space-y-0.5">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-mono text-sm font-semibold text-[color:var(--xmb-text)]">
                              {ob.tag}
                            </span>
                            <Badge tone={isProtected ? 'neutral' : 'primary'}>
                              {ob.protocol.toUpperCase()}
                            </Badge>
                            {isComplexLegacySocks ? <Badge tone="amber">需检查配置</Badge> : null}
                            {idx === 0 ? <Badge tone="green">默认主出站</Badge> : null}
                            {isProtected ? <Badge tone="neutral">系统保底</Badge> : null}
                          </div>
                          <div className="truncate font-mono text-xs text-[color:var(--xmb-text-muted)]">
                            {summarizeOutboundEndpoint(ob)}
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-1">
                          {canProbe ? (
                            <Button
                              variant="secondary"
                              size="sm"
                              disabled={probing}
                              onClick={() => {
                                void handleTestSingleOutbound(ob);
                              }}
                            >
                              <Play className="h-3 w-3" />
                              {probing ? '探测中…' : '从本节点测试'}
                            </Button>
                          ) : null}
                          <Button
                            variant="ghost"
                            size="icon"
                            aria-label={`编辑出站 ${ob.tag}`}
                            onClick={() => {
                              setEditingOutbound(ob);
                              setOutboundDrawerOpen(true);
                            }}
                          >
                            <Pencil className="h-3.5 w-3.5" />
                          </Button>
                          {!isProtected ? (
                            <Button
                              variant="ghost"
                              size="icon"
                              aria-label={`删除出站 ${ob.tag}`}
                              onClick={() => handleDeleteOutbound(ob.tag)}
                            >
                              <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                            </Button>
                          ) : null}
                        </div>
                      </div>

                      {probeRes ? (
                        <div
                          className={`rounded-md px-2.5 py-1.5 font-mono text-xs ${
                            probeRes.ok
                              ? 'bg-[color:var(--xmb-success)]/12 text-[color:var(--xmb-success)]'
                              : 'bg-[color:var(--xmb-danger)]/12 text-[color:var(--xmb-danger)]'
                          }`}
                        >
                          {probeRes.ok
                            ? `✓ ${probeRes.latencyMs || 1} ms · HTTP ${probeRes.status || 200}${
                                probeRes.egressIp
                                  ? ` · 出口 ${probeRes.egressIp}${probeRes.country ? ` (${probeRes.country})` : ''}`
                                  : ''
                              }`
                            : `✕ ${probeRes.error || '连接失败'}`}
                        </div>
                      ) : null}
                    </InnerTile>
                  );
                })}
              </div>
            </GlassCard>
          </div>

          <div className="space-y-3 lg:col-span-7">
            <GlassCard className="space-y-3 p-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-[color:var(--xmb-text)]">
                    分流规则列表 ({rules.length})
                  </h3>
                  <p className="text-xs text-[color:var(--xmb-text-muted)]">
                    自上而下按顺序匹配，可拖动卡片或点击上下箭头调整优先级
                  </p>
                </div>
                <Button size="sm" onClick={() => openRuleModal(null)}>
                  <Plus className="h-3.5 w-3.5" />
                  新建规则
                </Button>
              </div>

              <div className="flex flex-wrap items-center gap-1.5 rounded-[10px] bg-[color:var(--xmb-card-inner)] p-2.5">
                <span className="flex items-center gap-1 text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  <Sparkles className="h-3.5 w-3.5 text-[color:var(--xmb-inbound)]" />
                  内置模板：
                </span>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => applyTemplate('ai-socks')}
                >
                  AI 走 SOCKS5
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => applyTemplate('cn-direct')}
                >
                  国内直连
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => applyTemplate('block-ads')}
                >
                  屏蔽广告
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => applyTemplate('block-private')}
                >
                  屏蔽私有 IP
                </Button>
              </div>

              <InnerTile className="flex items-center justify-between border border-dashed border-[color:var(--xmb-border-subtle)] px-3 py-2 text-xs text-[color:var(--xmb-text-muted)]">
                <span>系统前置保护规则（自动置顶，不可删除）</span>
                <span className="font-mono">api → api · fwd-* → direct</span>
              </InnerTile>

              {rules.length === 0 ? (
                <InnerTile className="py-8 text-center text-xs text-[color:var(--xmb-text-muted)]">
                  暂无自定义分流规则，所有未匹配流量默认走列表首个出站（{outbounds[0]?.tag || 'direct'}）。
                </InnerTile>
              ) : (
                <div className="space-y-2">
                  {rules.map((rule, idx) => {
                    const isEnabled = rule.enabled !== false;
                    const targetTag = rule.outboundTag || rule.balancerTag || 'direct';
                    const matchers = summarizeRuleMatchers(rule);
                    const targetTone =
                      targetTag === 'blocked'
                        ? 'red'
                        : targetTag === 'direct'
                          ? 'green'
                          : 'primary';

                    return (
                      <div
                        key={`${idx}-${targetTag}-${rule.ruleTag || ''}`}
                        draggable
                        onDragStart={() => setDragIndex(idx)}
                        onDragOver={(e) => e.preventDefault()}
                        onDrop={() => {
                          if (dragIndex != null) {
                            moveRule(dragIndex, idx);
                            setDragIndex(null);
                          }
                        }}
                        className={`xmb-inner flex items-center justify-between gap-2 p-3 transition-opacity ${
                          isEnabled ? '' : 'opacity-55'
                        }`}
                      >
                        <div className="flex min-w-0 items-start gap-2">
                          <GripVertical className="mt-0.5 h-4 w-4 shrink-0 cursor-grab text-[color:var(--xmb-text-muted)]" />
                          <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="font-mono text-xs text-[color:var(--xmb-text-muted)]">
                                #{idx + 1}
                              </span>
                              {rule.ruleTag ? (
                                <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
                                  {rule.ruleTag}
                                </span>
                              ) : null}
                              <span className="text-xs text-[color:var(--xmb-text-muted)]">→</span>
                              <Badge tone={targetTone}>{targetTag}</Badge>
                            </div>
                            <div className="flex flex-wrap gap-1.5">
                              {matchers.map((chip) => (
                                <span
                                  key={chip}
                                  className="rounded bg-[color:var(--xmb-card)] px-2 py-0.5 font-mono text-[11px] text-[color:var(--xmb-text)]"
                                >
                                  {chip}
                                </span>
                              ))}
                            </div>
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-1">
                          <Button
                            variant="ghost"
                            size="icon"
                            disabled={idx === 0}
                            aria-label={`上移规则 ${idx + 1}`}
                            onClick={() => moveRule(idx, idx - 1)}
                          >
                            <ArrowUp className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            disabled={idx === rules.length - 1}
                            aria-label={`下移规则 ${idx + 1}`}
                            onClick={() => moveRule(idx, idx + 1)}
                          >
                            <ArrowDown className="h-3.5 w-3.5" />
                          </Button>
                          <Switch
                            checked={isEnabled}
                            aria-label={`启用规则 ${idx + 1}`}
                            onCheckedChange={(checked) => {
                              setRules((prev) => {
                                const copy = [...prev];
                                copy[idx] = { ...copy[idx], enabled: checked };
                                return copy;
                              });
                              setDirty(true);
                            }}
                          />
                          <Button
                            variant="ghost"
                            size="icon"
                            aria-label={`编辑规则 ${idx + 1}`}
                            onClick={() => openRuleModal(idx)}
                          >
                            <Pencil className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            variant="ghost"
                            size="icon"
                            aria-label={`删除规则 ${idx + 1}`}
                            onClick={() => {
                              setRules((prev) => prev.filter((_, i) => i !== idx));
                              setDirty(true);
                            }}
                          >
                            <Trash2 className="h-3.5 w-3.5 text-[color:var(--xmb-danger)]" />
                          </Button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </GlassCard>
          </div>
        </div>
      )}

      <NodeOutboundDrawer
        open={outboundDrawerOpen}
        onOpenChange={setOutboundDrawerOpen}
        editingOutbound={editingOutbound}
        existingTags={outboundTags}
        onSave={handleSaveOutboundItem}
      />

      <Modal
        open={linkModalOpen}
        onOpenChange={setLinkModalOpen}
        title="从分享链接导入节点出站"
        description="粘贴代理节点分享链接，自动解析为当前节点的上游出站。"
        footer={
          <>
            <Button variant="secondary" onClick={() => setLinkModalOpen(false)}>
              取消
            </Button>
            <Button onClick={handleImportShareLink}>解析并添加</Button>
          </>
        }
      >
        <OutboundLinkTextarea value={shareLinkInput} onChange={setShareLinkInput} />
      </Modal>

      <Modal
        open={ruleModalOpen}
        onOpenChange={setRuleModalOpen}
        title={editingRuleIdx != null ? `编辑分流规则 #${editingRuleIdx + 1}` : '新建分流规则'}
        description="同一条规则内填写的多个维度为「且 (AND)」关系；列表内不同规则自上而下依次匹配。"
        footer={
          <>
            <Button variant="secondary" onClick={() => setRuleModalOpen(false)}>
              取消
            </Button>
            <Button onClick={handleSaveRuleModal}>确认规则</Button>
          </>
        }
      >
        <div className="space-y-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                规则备注（可选）
              </span>
              <Input
                value={ruleTagName}
                onChange={(e) => setRuleTagName(e.target.value)}
                placeholder="例如 OpenAI 走住宅 SOCKS5"
              />
            </label>
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                目标出站 Outbound *
              </span>
              <NativeSelect
                value={ruleOutboundTag}
                onChange={(e) => setRuleOutboundTag(e.target.value)}
              >
                {outbounds.map((ob) => (
                  <option key={ob.tag} value={ob.tag}>
                    {ob.tag} ({ob.protocol})
                  </option>
                ))}
              </NativeSelect>
            </label>
          </div>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              匹配域名 Domain（每行或逗号分隔，支持 geosite:openai、domain:example.com、full:...）
            </span>
            <Textarea
              value={ruleDomains}
              onChange={(e) => setRuleDomains(e.target.value)}
              placeholder={'geosite:openai\ngeosite:anthropic'}
              className="font-mono text-xs"
            />
          </label>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
              匹配目标 IP / GeoIP（每行或逗号分隔，支持 geoip:private、geoip:cn、1.1.1.0/24）
            </span>
            <Textarea
              value={ruleIps}
              onChange={(e) => setRuleIps(e.target.value)}
              placeholder="geoip:private"
              className="min-h-[64px] font-mono text-xs"
            />
          </label>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                目标端口（如 53, 443, 1000-2000）
              </span>
              <Input
                value={rulePort}
                onChange={(e) => setRulePort(e.target.value)}
                placeholder="留空不限端口"
                className="font-mono text-xs"
              />
            </label>
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                传输网络
              </span>
              <NativeSelect
                value={ruleNetwork}
                onChange={(e) => setRuleNetwork(e.target.value)}
              >
                <option value="">不限 (TCP + UDP)</option>
                <option value="tcp">仅 TCP</option>
                <option value="udp">仅 UDP</option>
              </NativeSelect>
            </label>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                嗅探协议（逗号分隔，如 bittorrent, http, tls）
              </span>
              <Input
                value={ruleProtocols}
                onChange={(e) => setRuleProtocols(e.target.value)}
                placeholder="例如 bittorrent"
                className="font-mono text-xs"
              />
            </label>
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                来源入站 Tag（逗号分隔，可选）
              </span>
              <Input
                value={ruleInboundTags}
                onChange={(e) => setRuleInboundTags(e.target.value)}
                placeholder="留空匹配全部入站"
                className="font-mono text-xs"
              />
            </label>
          </div>
        </div>
      </Modal>
    </div>
  );
}
