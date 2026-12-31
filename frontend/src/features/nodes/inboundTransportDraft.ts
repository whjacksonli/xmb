import { toHeaders, toV2Headers } from '@/lib/xray/headers';
import {
  XMUX_FRESH_DEFAULTS,
  xhttpUplinkMethods,
  type XHttpMode,
} from '@/schemas/protocols/stream/xhttp';
import type { BbrProfile, QuicCongestion } from '@/schemas/protocols/stream/finalmask';
import type { TlsFingerprint, UtlsFingerprint } from '@/schemas/protocols/security/tls';

export const REALITY_FINGERPRINT_OPTIONS: ReadonlyArray<{
  value: UtlsFingerprint;
  label: string;
}> = [
  { value: 'chrome', label: 'Chrome (默认推荐)' },
  { value: 'safari', label: 'Safari' },
  { value: 'firefox', label: 'Firefox' },
  { value: 'ios', label: 'iOS' },
  { value: 'android', label: 'Android' },
  { value: 'edge', label: 'Edge' },
  { value: 'random', label: 'Random (每次启动随机)' },
  { value: 'randomized', label: 'Randomized (完全随机化)' },
  { value: 'randomizednoalpn', label: 'Randomized (无 ALPN)' },
  { value: '360', label: '360 浏览器' },
  { value: 'qq', label: 'QQ 浏览器' },
];

export const TLS_FINGERPRINT_OPTIONS: ReadonlyArray<{
  value: TlsFingerprint;
  label: string;
}> = [
  ...REALITY_FINGERPRINT_OPTIONS,
  { value: '', label: '不指定 (使用客户端默认)' },
  { value: 'unsafe', label: 'Unsafe (Go 原生 TLS)' },
];

const VALID_REALITY_FPS = new Set<string>(REALITY_FINGERPRINT_OPTIONS.map((o) => o.value));
const VALID_TLS_FPS = new Set<string>(TLS_FINGERPRINT_OPTIONS.map((o) => o.value));

export function coerceRealityFingerprint(raw: unknown): UtlsFingerprint {
  if (typeof raw === 'string' && VALID_REALITY_FPS.has(raw.toLowerCase())) {
    return raw.toLowerCase() as UtlsFingerprint;
  }
  return 'chrome';
}

export function coerceTlsFingerprint(raw: unknown): TlsFingerprint {
  if (typeof raw === 'string' && VALID_TLS_FPS.has(raw.toLowerCase())) {
    return raw.toLowerCase() as TlsFingerprint;
  }
  return 'chrome';
}

export interface HeaderDraftRow {
  rowKey: string;
  name: string;
  value: string;
}

let headerRowCounter = 0;

export function nextHeaderRowKey(): string {
  headerRowCounter += 1;
  return `hdr-${headerRowCounter}`;
}

export function parseHeaderRows(rawHeaders: unknown): HeaderDraftRow[] {
  return toHeaders(rawHeaders).map((entry) => ({
    rowKey: nextHeaderRowKey(),
    name: entry.name,
    value: entry.value,
  }));
}

export function serializeHeaderRows(rows: HeaderDraftRow[]): Record<string, string> {
  const map = toV2Headers(
    rows.map((r) => ({ name: r.name.trim(), value: r.value.trim() })),
    false,
  );
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(map)) {
    if (typeof v === 'string') {
      out[k] = v;
    }
  }
  return out;
}

export type HysteriaCongestionPick = '' | QuicCongestion;

export interface HysteriaTransportDraft {
  udpHopEnabled: boolean;
  udpHopPorts: string;
  udpHopInterval: string;
  congestion: HysteriaCongestionPick;
  bbrProfile: BbrProfile;
  brutalUp: string;
  brutalDown: string;
  salamanderEnabled: boolean;
  salamanderPassword: string;
}

export function createDefaultHysteriaDraft(): HysteriaTransportDraft {
  return {
    udpHopEnabled: false,
    udpHopPorts: '20000-50000',
    udpHopInterval: '5-10',
    congestion: 'bbr',
    bbrProfile: 'standard',
    brutalUp: '100 mbps',
    brutalDown: '100 mbps',
    salamanderEnabled: false,
    salamanderPassword: '',
  };
}

function asRecord(raw: unknown): Record<string, unknown> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  return {};
}

export function parseHysteriaTransportDraft(stream: Record<string, unknown>): HysteriaTransportDraft {
  const fm = asRecord(stream.finalmask);
  const hasQuic = fm.quicParams != null && typeof fm.quicParams === 'object';
  const qp = asRecord(fm.quicParams);
  const hop = asRecord(qp.udpHop);
  const hopPorts = typeof hop.ports === 'string' ? hop.ports.trim() : '';
  const hopIntervalRaw = hop.interval;
  const hopInterval =
    typeof hopIntervalRaw === 'number'
      ? String(hopIntervalRaw)
      : typeof hopIntervalRaw === 'string' && hopIntervalRaw.trim()
        ? hopIntervalRaw.trim()
        : '5-10';

  let congestion: HysteriaCongestionPick = '';
  if (hasQuic) {
    const rawCong = typeof qp.congestion === 'string' ? qp.congestion : 'bbr';
    if (
      rawCong === 'bbr' ||
      rawCong === 'reno' ||
      rawCong === 'brutal' ||
      rawCong === 'force-brutal'
    ) {
      congestion = rawCong;
    } else {
      congestion = 'bbr';
    }
  }

  const rawProfile = typeof qp.bbrProfile === 'string' ? qp.bbrProfile : 'standard';
  const bbrProfile: BbrProfile =
    rawProfile === 'conservative' || rawProfile === 'aggressive' ? rawProfile : 'standard';

  let salamanderEnabled = false;
  let salamanderPassword = '';
  if (Array.isArray(fm.udp)) {
    for (const item of fm.udp) {
      const m = asRecord(item);
      if (m.type === 'salamander') {
        const s = asRecord(m.settings);
        salamanderEnabled = true;
        salamanderPassword = typeof s.password === 'string' ? s.password : '';
        break;
      }
    }
  }

  return {
    udpHopEnabled: hopPorts.length > 0,
    udpHopPorts: hopPorts || '20000-50000',
    udpHopInterval: hopInterval,
    congestion,
    bbrProfile,
    brutalUp: typeof qp.brutalUp === 'string' && qp.brutalUp.trim() ? qp.brutalUp : '100 mbps',
    brutalDown:
      typeof qp.brutalDown === 'string' && qp.brutalDown.trim() ? qp.brutalDown : '100 mbps',
    salamanderEnabled,
    salamanderPassword,
  };
}

export function validateUdpHopPorts(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) {
    return '开启 Hysteria2 端口跳跃时请填写跳跃端口段（如 20000-50000）';
  }
  const segments = trimmed
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  if (segments.length === 0) {
    return '跳跃端口段格式无效，请填写如 20000-50000';
  }
  for (const seg of segments) {
    const m = /^(\d+)(?:-(\d+))?$/.exec(seg);
    if (!m) {
      return `跳跃端口段「${seg}」格式无效，请使用 20000-50000 或逗号分隔端口`;
    }
    const from = Number(m[1]);
    const to = m[2] ? Number(m[2]) : from;
    if (from < 1 || to > 65535 || from > to) {
      return `跳跃端口段「${seg}」超出 1–65535 有效范围`;
    }
  }
  return null;
}

export function validateHysteriaTransportDraft(draft: HysteriaTransportDraft): string | null {
  if (draft.udpHopEnabled) {
    const portErr = validateUdpHopPorts(draft.udpHopPorts);
    if (portErr) return portErr;
    const interval = draft.udpHopInterval.trim();
    if (!interval || !/^\d+(?:-\d+)?$/.test(interval)) {
      return '端口跳跃间隔需为正整数或区间（如 5-10 秒）';
    }
    const parts = interval.split('-').map(Number);
    if (parts.some((n) => n < 1) || (parts.length === 2 && parts[0] > parts[1])) {
      return '端口跳跃间隔范围不合法（起始秒数不能大于结束秒数，且至少为 1 秒）';
    }
  }
  if (
    (draft.congestion === 'brutal' || draft.congestion === 'force-brutal') &&
    (!draft.brutalUp.trim() || !draft.brutalDown.trim())
  ) {
    return '选择 Brutal 拥塞控制时请填写服务端上行与下行带宽（如 100 mbps）';
  }
  if (draft.salamanderEnabled && !draft.salamanderPassword.trim()) {
    return '开启 Salamander UDP 混淆时请填写或随机生成混淆密码';
  }
  return null;
}

export function applyHysteriaTransportDraft(
  streamSeed: Record<string, unknown>,
  draft: HysteriaTransportDraft,
): void {
  const prevFm = asRecord(streamSeed.finalmask);
  const prevQuic = asRecord(prevFm.quicParams);
  const preservedQuic: Record<string, unknown> = { ...prevQuic };
  delete preservedQuic.congestion;
  delete preservedQuic.bbrProfile;
  delete preservedQuic.brutalUp;
  delete preservedQuic.brutalDown;
  delete preservedQuic.udpHop;

  const hasPreservedQuicKeys = Object.keys(preservedQuic).length > 0;
  const shouldEmitQuic =
    draft.udpHopEnabled || draft.congestion !== '' || hasPreservedQuicKeys;

  const nextFm: Record<string, unknown> = { ...prevFm };

  if (shouldEmitQuic) {
    const effectiveCong: QuicCongestion = draft.congestion || 'bbr';
    const nextQuic: Record<string, unknown> = {
      ...preservedQuic,
      congestion: effectiveCong,
    };
    if (effectiveCong === 'bbr') {
      nextQuic.bbrProfile = draft.bbrProfile || 'standard';
    }
    if (effectiveCong === 'brutal' || effectiveCong === 'force-brutal') {
      nextQuic.brutalUp = draft.brutalUp.trim();
      nextQuic.brutalDown = draft.brutalDown.trim();
    }
    if (draft.udpHopEnabled) {
      nextQuic.udpHop = {
        ports: draft.udpHopPorts.trim(),
        interval: draft.udpHopInterval.trim() || '5-10',
      };
    }
    nextFm.quicParams = nextQuic;
  } else {
    delete nextFm.quicParams;
  }

  const otherUdpMasks = Array.isArray(prevFm.udp)
    ? prevFm.udp.filter((m) => asRecord(m).type !== 'salamander')
    : [];

  if (draft.salamanderEnabled && draft.salamanderPassword.trim()) {
    nextFm.udp = [
      {
        type: 'salamander',
        settings: { password: draft.salamanderPassword.trim() },
      },
      ...otherUdpMasks,
    ];
  } else if (otherUdpMasks.length > 0) {
    nextFm.udp = otherUdpMasks;
  } else {
    delete nextFm.udp;
  }

  const hasTcp = Array.isArray(nextFm.tcp) && nextFm.tcp.length > 0;
  const hasUdp = Array.isArray(nextFm.udp) && nextFm.udp.length > 0;
  if (!hasTcp && !hasUdp && nextFm.quicParams == null) {
    delete streamSeed.finalmask;
  } else {
    streamSeed.finalmask = nextFm;
  }
}

export type XhttpDownloadSecurity = 'none' | 'tls' | 'reality';

export interface XhttpDownloadDraft {
  enabled: boolean;
  address: string;
  port: string;
  path: string;
  host: string;
  xPaddingBytes: string;
  security: XhttpDownloadSecurity;
  tlsServerName: string;
  tlsFingerprint: TlsFingerprint;
  tlsAlpn: string;
  realityPublicKey: string;
  realityServerName: string;
  realityShortId: string;
  realityFingerprint: UtlsFingerprint;
  realitySpiderX: string;
}

export interface XhttpTransportDraft {
  path: string;
  host: string;
  mode: XHttpMode;
  download: XhttpDownloadDraft;
  advancedOpen: boolean;
  xPaddingBytes: string;
  xPaddingObfsMode: boolean;
  xPaddingPlacement: string;
  xPaddingHeader: string;
  xPaddingKey: string;
  xPaddingMethod: string;
  uplinkHTTPMethod: string;
  sessionIDPlacement: string;
  sessionIDKey: string;
  seqPlacement: string;
  seqKey: string;
  noGRPCHeader: boolean;
  noSSEHeader: boolean;
  headers: HeaderDraftRow[];
  enableXmux: boolean;
  xmuxMaxConnections: string;
  xmuxMaxConcurrency: string;
  xmuxCMaxReuseTimes: string;
  xmuxHMaxRequestTimes: string;
  xmuxHMaxReusableSecs: string;
}

export function createDefaultXhttpDraft(randomPath = '/'): XhttpTransportDraft {
  return {
    path: randomPath,
    host: '',
    mode: 'auto',
    download: {
      enabled: false,
      address: '',
      port: '443',
      path: randomPath,
      host: '',
      xPaddingBytes: '',
      security: 'reality',
      tlsServerName: '',
      tlsFingerprint: 'chrome',
      tlsAlpn: 'h2,http/1.1',
      realityPublicKey: '',
      realityServerName: '',
      realityShortId: '',
      realityFingerprint: 'chrome',
      realitySpiderX: '/',
    },
    advancedOpen: false,
    xPaddingBytes: '100-1000',
    xPaddingObfsMode: false,
    xPaddingPlacement: '',
    xPaddingHeader: '',
    xPaddingKey: '',
    xPaddingMethod: '',
    uplinkHTTPMethod: '',
    sessionIDPlacement: '',
    sessionIDKey: '',
    seqPlacement: '',
    seqKey: '',
    noGRPCHeader: false,
    noSSEHeader: false,
    headers: [],
    enableXmux: false,
    xmuxMaxConnections: String(XMUX_FRESH_DEFAULTS.maxConnections ?? 3),
    xmuxMaxConcurrency: String(XMUX_FRESH_DEFAULTS.maxConcurrency ?? ''),
    xmuxCMaxReuseTimes: String(XMUX_FRESH_DEFAULTS.cMaxReuseTimes ?? 0),
    xmuxHMaxRequestTimes: String(XMUX_FRESH_DEFAULTS.hMaxRequestTimes ?? '600-900'),
    xmuxHMaxReusableSecs: String(XMUX_FRESH_DEFAULTS.hMaxReusableSecs ?? '1800-3000'),
  };
}

function asStr(v: unknown, fallback = ''): string {
  if (typeof v === 'string') return v;
  if (typeof v === 'number' && Number.isFinite(v)) return String(v);
  return fallback;
}

export function parseXhttpTransportDraft(stream: Record<string, unknown>): XhttpTransportDraft {
  const rawXh = asRecord(stream.xhttpSettings);
  const extra = asRecord(rawXh.extra);
  const xh: Record<string, unknown> = { ...extra, ...rawXh };
  const path = typeof xh.path === 'string' && xh.path ? xh.path : '/';
  const host = typeof xh.host === 'string' ? xh.host : '';
  const rawMode = typeof xh.mode === 'string' ? xh.mode : 'auto';
  const mode: XHttpMode =
    rawMode === 'packet-up' || rawMode === 'stream-up' || rawMode === 'stream-one'
      ? rawMode
      : 'auto';

  const dlRaw = asRecord(xh.downloadSettings);
  const dlEnabled = Object.keys(dlRaw).length > 0 && mode !== 'stream-one';
  const dlXh = asRecord(dlRaw.xhttpSettings);
  const dlSecRaw = typeof dlRaw.security === 'string' ? dlRaw.security.toLowerCase() : 'none';
  const dlSec: XhttpDownloadSecurity =
    dlSecRaw === 'tls' || dlSecRaw === 'reality' ? dlSecRaw : 'none';
  const dlTls = asRecord(dlRaw.tlsSettings);
  const dlRl = asRecord(dlRaw.realitySettings);
  const dlAlpn = Array.isArray(dlTls.alpn)
    ? dlTls.alpn.filter((x): x is string => typeof x === 'string').join(',')
    : 'h2,http/1.1';
  const rlPubKey =
    (typeof dlRl.password === 'string' && dlRl.password) ||
    (typeof dlRl.publicKey === 'string' && dlRl.publicKey) ||
    '';

  const headers = parseHeaderRows(xh.headers);
  const xmux = asRecord(xh.xmux);
  const enableXmux = Boolean(xh.enableXmux) || Object.keys(xmux).length > 0;
  const xPaddingBytes = asStr(xh.xPaddingBytes, '100-1000');
  const xPaddingObfsMode = Boolean(xh.xPaddingObfsMode);
  const uplinkHTTPMethod = asStr(xh.uplinkHTTPMethod);
  const sessionIDPlacement = asStr(xh.sessionIDPlacement);
  const seqPlacement = asStr(xh.seqPlacement);
  const noGRPCHeader = Boolean(xh.noGRPCHeader);
  const noSSEHeader = Boolean(xh.noSSEHeader);

  const hasNonDefaultAdvanced =
    (xPaddingBytes !== '' && xPaddingBytes !== '100-1000') ||
    xPaddingObfsMode ||
    uplinkHTTPMethod !== '' ||
    sessionIDPlacement !== '' ||
    seqPlacement !== '' ||
    noGRPCHeader ||
    noSSEHeader ||
    headers.length > 0 ||
    enableXmux;

  return {
    path,
    host,
    mode,
    download: {
      enabled: dlEnabled,
      address: asStr(dlRaw.address),
      port: asStr(dlRaw.port, '443'),
      path: typeof dlXh.path === 'string' && dlXh.path ? dlXh.path : path,
      host: asStr(dlXh.host),
      xPaddingBytes: asStr(dlXh.xPaddingBytes),
      security: dlEnabled ? dlSec : 'reality',
      tlsServerName: asStr(dlTls.serverName),
      tlsFingerprint: coerceTlsFingerprint(dlTls.fingerprint),
      tlsAlpn: dlAlpn,
      realityPublicKey: rlPubKey,
      realityServerName: asStr(dlRl.serverName),
      realityShortId: asStr(dlRl.shortId),
      realityFingerprint: coerceRealityFingerprint(dlRl.fingerprint),
      realitySpiderX: asStr(dlRl.spiderX, '/'),
    },
    advancedOpen: hasNonDefaultAdvanced,
    xPaddingBytes,
    xPaddingObfsMode,
    xPaddingPlacement: asStr(xh.xPaddingPlacement),
    xPaddingHeader: asStr(xh.xPaddingHeader),
    xPaddingKey: asStr(xh.xPaddingKey),
    xPaddingMethod: asStr(xh.xPaddingMethod),
    uplinkHTTPMethod,
    sessionIDPlacement,
    sessionIDKey: asStr(xh.sessionIDKey),
    seqPlacement,
    seqKey: asStr(xh.seqKey),
    noGRPCHeader,
    noSSEHeader,
    headers,
    enableXmux,
    xmuxMaxConnections: asStr(
      xmux.maxConnections,
      String(XMUX_FRESH_DEFAULTS.maxConnections ?? 3),
    ),
    xmuxMaxConcurrency: asStr(xmux.maxConcurrency, ''),
    xmuxCMaxReuseTimes: asStr(xmux.cMaxReuseTimes, '0'),
    xmuxHMaxRequestTimes: asStr(xmux.hMaxRequestTimes, '600-900'),
    xmuxHMaxReusableSecs: asStr(xmux.hMaxReusableSecs, '1800-3000'),
  };
}

export function deriveXhttpDownloadFromInbound(
  streamRaw: unknown,
  port: number | undefined,
  fallbackHost: string,
): Partial<XhttpDownloadDraft> {
  const stream =
    typeof streamRaw === 'string'
      ? (() => {
          try {
            return asRecord(JSON.parse(streamRaw));
          } catch {
            return {};
          }
        })()
      : asRecord(streamRaw);

  const xh = asRecord(stream.xhttpSettings);
  const secRaw = typeof stream.security === 'string' ? stream.security.toLowerCase() : 'none';
  const security: XhttpDownloadSecurity =
    secRaw === 'tls' || secRaw === 'reality' ? secRaw : 'none';
  const tls = asRecord(stream.tlsSettings);
  const tlsSub = asRecord(tls.settings);
  const rl = asRecord(stream.realitySettings);
  const rlSub = asRecord(rl.settings);
  const serverNames = Array.isArray(rl.serverNames)
    ? rl.serverNames.filter((s): s is string => typeof s === 'string')
    : [];
  const shortIds = Array.isArray(rl.shortIds)
    ? rl.shortIds.filter((s): s is string => typeof s === 'string')
    : [];
  const alpnArr = Array.isArray(tls.alpn)
    ? tls.alpn.filter((s): s is string => typeof s === 'string')
    : [];

  return {
    enabled: true,
    address: fallbackHost || asStr(xh.host) || asStr(tls.serverName),
    port: port && port > 0 ? String(port) : '443',
    path: typeof xh.path === 'string' && xh.path ? xh.path : '/',
    host: asStr(xh.host),
    xPaddingBytes: asStr(xh.xPaddingBytes),
    security,
    tlsServerName: asStr(tls.serverName),
    tlsFingerprint: coerceTlsFingerprint(tlsSub.fingerprint ?? tls.fingerprint),
    tlsAlpn: alpnArr.length > 0 ? alpnArr.join(',') : 'h2,http/1.1',
    realityPublicKey: asStr(rlSub.publicKey ?? rl.publicKey),
    realityServerName: asStr(rlSub.serverName) || serverNames[0] || '',
    realityShortId: shortIds[0] || '',
    realityFingerprint: coerceRealityFingerprint(rlSub.fingerprint ?? rl.fingerprint),
    realitySpiderX: asStr(rlSub.spiderX, '/'),
  };
}

export function validateXhttpTransportDraft(draft: XhttpTransportDraft): string | null {
  if (draft.download.enabled && draft.mode === 'stream-one') {
    return 'XHTTP 传输模式为 stream-one 时不支持开启上下行分离（独立下载通道）';
  }
  if (draft.download.enabled) {
    if (!draft.download.address.trim()) {
      return '开启 XHTTP 独立下载通道时，请填写下载连接地址（域名或 IP）';
    }
    const dlPort = Math.trunc(Number(draft.download.port) || 0);
    if (dlPort < 1 || dlPort > 65535) {
      return 'XHTTP 独立下载通道端口必须在 1–65535 之间';
    }
    if (draft.download.security === 'reality') {
      const pub = draft.download.realityPublicKey.trim();
      if (!pub || !/^[A-Za-z0-9_-]{43}$/.test(pub)) {
        return 'XHTTP 独立下载通道为 REALITY 模式时，需填写有效的 32 字节 Base64URL 公钥（43 字符）';
      }
      const sid = draft.download.realityShortId.trim();
      if (sid && (sid.length > 16 || sid.length % 2 !== 0 || !/^[0-9a-fA-F]+$/.test(sid))) {
        return 'XHTTP 独立下载通道 REALITY ShortId 必须为偶数位十六进制字符串（最多 16 个字符）';
      }
    }
  }
  const allowedMethods = xhttpUplinkMethods(draft.mode);
  const pickedMethod = allowedMethods.find((m) => m.value === draft.uplinkHTTPMethod);
  if (pickedMethod?.disabled) {
    return `上行 HTTP 方法 ${draft.uplinkHTTPMethod} 仅在 packet-up 模式下可用`;
  }
  return null;
}

export function applyXhttpTransportDraft(
  streamSeed: Record<string, unknown>,
  draft: XhttpTransportDraft,
): void {
  const prevXh = asRecord(streamSeed.xhttpSettings);
  const nextXh: Record<string, unknown> = {
    ...prevXh,
    path: draft.path.trim() || '/',
    host: draft.host.trim(),
    mode: draft.mode,
    xPaddingBytes: draft.xPaddingBytes.trim(),
    xPaddingObfsMode: draft.xPaddingObfsMode,
    xPaddingPlacement: draft.xPaddingPlacement.trim(),
    xPaddingHeader: draft.xPaddingHeader.trim(),
    xPaddingKey: draft.xPaddingKey.trim(),
    xPaddingMethod: draft.xPaddingMethod.trim(),
    uplinkHTTPMethod: draft.uplinkHTTPMethod,
    sessionIDPlacement: draft.sessionIDPlacement.trim(),
    sessionIDKey: draft.sessionIDKey.trim(),
    seqPlacement: draft.seqPlacement.trim(),
    seqKey: draft.seqKey.trim(),
    noGRPCHeader: draft.noGRPCHeader,
    noSSEHeader: draft.noSSEHeader,
    headers: serializeHeaderRows(draft.headers),
    enableXmux: draft.enableXmux,
  };
  delete nextXh.extra;

  if (draft.enableXmux) {
    const prevXmux = asRecord(prevXh.xmux);
    const maxConn = draft.xmuxMaxConnections.trim();
    const maxConc = draft.xmuxMaxConcurrency.trim();
    nextXh.xmux = {
      ...prevXmux,
      maxConnections: maxConn === '' ? '' : /^\d+$/.test(maxConn) ? Number(maxConn) : maxConn,
      maxConcurrency: maxConc === '' ? '' : /^\d+$/.test(maxConc) ? Number(maxConc) : maxConc,
      cMaxReuseTimes: draft.xmuxCMaxReuseTimes.trim(),
      hMaxRequestTimes: draft.xmuxHMaxRequestTimes.trim(),
      hMaxReusableSecs: draft.xmuxHMaxReusableSecs.trim(),
    };
  } else {
    delete nextXh.xmux;
  }

  if (draft.download.enabled && draft.mode !== 'stream-one') {
    const dlPort = Math.trunc(Number(draft.download.port) || 443);
    const dlPadding =
      (draft.download.xPaddingBytes ?? '').trim() || draft.xPaddingBytes.trim();
    const dlXh: Record<string, unknown> = {
      path: draft.download.path.trim() || nextXh.path,
      host: draft.download.host.trim(),
      ...(dlPadding ? { xPaddingBytes: dlPadding } : {}),
    };
    const dlObj: Record<string, unknown> = {
      network: 'xhttp',
      address: draft.download.address.trim(),
      port: dlPort,
      security: draft.download.security,
      xhttpSettings: dlXh,
    };
    if (draft.download.security === 'tls') {
      const alpnList = draft.download.tlsAlpn
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      const tlsObj: Record<string, unknown> = {
        serverName: draft.download.tlsServerName.trim(),
      };
      if (draft.download.tlsFingerprint) {
        tlsObj.fingerprint = draft.download.tlsFingerprint;
      }
      if (alpnList.length > 0) {
        tlsObj.alpn = alpnList;
      }
      dlObj.tlsSettings = tlsObj;
    } else if (draft.download.security === 'reality') {
      const cleanPub = draft.download.realityPublicKey.trim();
      const rlObj: Record<string, unknown> = {
        serverName: draft.download.realityServerName.trim(),
        fingerprint: draft.download.realityFingerprint || 'chrome',
        publicKey: cleanPub,
        password: cleanPub,
        shortId: draft.download.realityShortId.trim(),
        spiderX: draft.download.realitySpiderX.trim() || '/',
      };
      dlObj.realitySettings = rlObj;
    }
    nextXh.downloadSettings = dlObj;
  } else {
    delete nextXh.downloadSettings;
  }

  streamSeed.xhttpSettings = nextXh;
}

export interface HttpUpgradeTransportDraft {
  path: string;
  host: string;
  acceptProxyProtocol: boolean;
  headers: HeaderDraftRow[];
}

export function createDefaultHttpUpgradeDraft(randomPath = '/'): HttpUpgradeTransportDraft {
  return {
    path: randomPath,
    host: '',
    acceptProxyProtocol: false,
    headers: [],
  };
}

export function parseHttpUpgradeTransportDraft(
  stream: Record<string, unknown>,
): HttpUpgradeTransportDraft {
  const hu = asRecord(stream.httpupgradeSettings);
  return {
    path: typeof hu.path === 'string' && hu.path ? hu.path : '/',
    host: typeof hu.host === 'string' ? hu.host : '',
    acceptProxyProtocol: Boolean(hu.acceptProxyProtocol),
    headers: parseHeaderRows(hu.headers),
  };
}

export function applyHttpUpgradeTransportDraft(
  streamSeed: Record<string, unknown>,
  draft: HttpUpgradeTransportDraft,
): void {
  const prevHu = asRecord(streamSeed.httpupgradeSettings);
  streamSeed.httpupgradeSettings = {
    ...prevHu,
    path: draft.path.trim() || '/',
    host: draft.host.trim(),
    acceptProxyProtocol: draft.acceptProxyProtocol,
    headers: serializeHeaderRows(draft.headers),
  };
}
