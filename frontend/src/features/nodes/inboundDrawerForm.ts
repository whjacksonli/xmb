import {
  formValuesToWirePayload,
  rawInboundToFormValues,
  type RawInboundRow,
} from '@/lib/xray/inbound-form-adapter';
import { createDefaultInboundSettings } from '@/lib/xray/inbound-defaults';
import { canEnableTlsFlow } from '@/lib/xray/protocol-capabilities';
import {
  DEFAULT_REALITY_HOST,
  DEFAULT_REALITY_TARGET,
  fillStreamDefaults,
} from '@/lib/xray/stream-defaults';
import { composeInboundTag } from '@/lib/xray/inbound-tag';
import { vlessEncryptionAuthKind, type VlessAuthKind } from '@/lib/xray/vless-encryption';
import type { TlsFingerprint, UtlsFingerprint } from '@/schemas/protocols/security/tls';
import { RandomUtil } from '@/utils';
import {
  applyHttpUpgradeTransportDraft,
  applyHysteriaTransportDraft,
  applyXhttpTransportDraft,
  coerceRealityFingerprint,
  coerceTlsFingerprint,
  createDefaultHttpUpgradeDraft,
  createDefaultHysteriaDraft,
  createDefaultXhttpDraft,
  parseHttpUpgradeTransportDraft,
  parseHysteriaTransportDraft,
  parseXhttpTransportDraft,
  validateHysteriaTransportDraft,
  validateXhttpTransportDraft,
  type HttpUpgradeTransportDraft,
  type HysteriaTransportDraft,
  type XhttpTransportDraft,
} from './inboundTransportDraft';
import type { RealityPresetSelection } from './NodeRealityTab';

export const PROTOCOLS = [
  { value: 'vless', label: 'VLESS' },
  { value: 'vmess', label: 'VMess' },
  { value: 'trojan', label: 'Trojan' },
  { value: 'shadowsocks', label: 'Shadowsocks' },
  { value: 'hysteria', label: 'Hysteria2' },
] as const;

export const SS_METHODS = [
  '2022-blake3-aes-256-gcm',
  '2022-blake3-aes-128-gcm',
  '2022-blake3-chacha20-poly1305',
  'aes-256-gcm',
  'chacha20-ietf-poly1305',
] as const;

export const VLESS_AUTH_OPTIONS: ReadonlyArray<{ value: VlessAuthKind; label: string }> = [
  { value: 'x25519', label: 'X25519 (native)' },
  { value: 'mlkem768', label: 'ML-KEM-768 (native)' },
  { value: 'x25519_xorpub', label: 'X25519 (xorpub)' },
  { value: 'x25519_random', label: 'X25519 (random)' },
  { value: 'mlkem768_xorpub', label: 'ML-KEM-768 (xorpub)' },
  { value: 'mlkem768_random', label: 'ML-KEM-768 (random)' },
];

export const VLESS_AUTH_LABELS: Record<VlessAuthKind, string> = {
  x25519: 'X25519 (native)',
  mlkem768: 'ML-KEM-768 (native)',
  x25519_xorpub: 'X25519 (xorpub)',
  x25519_random: 'X25519 (random)',
  mlkem768_xorpub: 'ML-KEM-768 (xorpub)',
  mlkem768_random: 'ML-KEM-768 (random)',
};

export const STEPS = [
  { index: 0, title: '1. 协议与端口' },
  { index: 1, title: '2. 传输配置' },
  { index: 2, title: '3. 安全与 REALITY' },
  { index: 3, title: '4. 嗅探与高级' },
] as const;

export interface FallbackDraftRow {
  rowKey: string;
  childId: number | null;
  name: string;
  alpn: string;
  path: string;
  dest: string;
  xver: number;
}

export interface LimitFallbackDraft {
  afterBytes: string;
  bytesPerSec: string;
  burstBytesPerSec: string;
}

export const EMPTY_LIMIT_FALLBACK: LimitFallbackDraft = {
  afterBytes: '0',
  bytesPerSec: '0',
  burstBytesPerSec: '0',
};

export interface SiblingInboundOption {
  id: number;
  remark?: string;
  tag?: string;
  protocol?: string;
  port?: number;
  streamSettings?: unknown;
}

export interface InboundDrawerDraft {
  step: number;
  remark: string;
  enable: boolean;
  protocol: string;
  listen: string;
  port: string;
  network: string;
  security: string;
  vlessDecryption: string;
  vlessEncryption: string;
  vlessAuthPick: VlessAuthKind;
  wsPath: string;
  wsHost: string;
  grpcServiceName: string;
  httpUpgradeDraft: HttpUpgradeTransportDraft;
  xhttpDraft: XhttpTransportDraft;
  hysteriaDraft: HysteriaTransportDraft;
  realityTarget: string;
  realityServerNames: string;
  realityPrivateKey: string;
  realityPublicKey: string;
  realityShortIds: string;
  realityFingerprint: UtlsFingerprint;
  limitFallbackOpen: boolean;
  limitFallbackUpload: LimitFallbackDraft;
  limitFallbackDownload: LimitFallbackDraft;
  tlsServerName: string;
  tlsCertFile: string;
  tlsKeyFile: string;
  tlsFingerprint: TlsFingerprint;
  tlsCertPin: string;
  tlsVerifyCertByName: string;
  ssMethod?: string;
  ssPassword?: string;
  sniffingEnabled: boolean;
  shareAddrStrategy: 'node' | 'listen' | 'custom';
  shareAddr: string;
  forceDirectSub: boolean;
}

export interface InboundWireBuildInput {
  isEdit: boolean;
  editingRow: (RawInboundRow & { id?: number }) | null;
  nodeId: number;
  isLocalNode: boolean;
  remark: string;
  enable: boolean;
  protocol: string;
  listen: string;
  port: string;
  network: string;
  security: string;
  vlessDecryption: string;
  vlessEncryption: string;
  hasVlessDecryption: boolean;
  canHostFallbacks: boolean;
  fallbacks: FallbackDraftRow[];
  hadStoredFallbacks: boolean;
  wsPath: string;
  wsHost: string;
  grpcServiceName: string;
  httpUpgradeDraft: HttpUpgradeTransportDraft;
  xhttpDraft: XhttpTransportDraft;
  hysteriaDraft: HysteriaTransportDraft;
  realityTarget: string;
  realityServerNames: string;
  realityPrivateKey: string;
  realityPublicKey: string;
  realityShortIds: string;
  realityFingerprint: UtlsFingerprint;
  limitFallbackUpload: LimitFallbackDraft;
  limitFallbackDownload: LimitFallbackDraft;
  tlsServerName: string;
  tlsCertFile: string;
  tlsKeyFile: string;
  tlsFingerprint: TlsFingerprint;
  tlsCertPin: string;
  tlsVerifyCertByName: string;
  ssMethod: string;
  ssPassword: string;
  sniffingEnabled: boolean;
  shareAddrStrategy: 'node' | 'listen' | 'custom';
  shareAddr: string;
  forceDirectSub: boolean;
}

export interface FallbackSyncPayload {
  fallbacks: Array<{
    childId: number;
    name: string;
    alpn: string;
    path: string;
    dest: string;
    xver: number;
    sortOrder: number;
  }>;
}

export type InboundWireBuildResult =
  | { ok: false; error: string; step: number }
  | {
      ok: true;
      wire: ReturnType<typeof formValuesToWirePayload>;
      activeFallbacks: FallbackDraftRow[];
      shouldSyncFallbacks: boolean;
      fallbackPayload: FallbackSyncPayload;
    };

const LEGACY_DEFAULT_OCSP_STAPLING = 3600;
const HOSTNAME_ONLY_RE =
  /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$/;

export function extractRealityTargetHost(target: string): string {
  const trimmed = target.trim();
  if (!trimmed || trimmed.startsWith('[')) return '';
  const idx = trimmed.lastIndexOf(':');
  const candidate = (idx > 0 ? trimmed.slice(0, idx) : trimmed).trim();
  if (!candidate || candidate.startsWith('*.') || /^\d+\.\d+\.\d+\.\d+$/.test(candidate)) {
    return '';
  }
  return HOSTNAME_ONLY_RE.test(candidate) ? candidate : '';
}

export function mergeRealityTargetServerNames(
  target: string,
  rawNames: ReadonlyArray<string>,
): string[] {
  const cleaned = rawNames.map((s) => s.trim()).filter(Boolean);
  const targetHost = extractRealityTargetHost(target);
  if (!targetHost) {
    return cleaned;
  }
  const exists = cleaned.some((n) => n.toLowerCase() === targetHost.toLowerCase());
  if (exists) {
    return cleaned;
  }
  return [targetHost, ...cleaned];
}

function findPrimaryFileCert(
  certs: Array<Record<string, unknown>>,
): Record<string, unknown> | undefined {
  return certs.find(
    (c) =>
      (typeof c.certificateFile === 'string' && c.certificateFile.trim() !== '') ||
      (typeof c.keyFile === 'string' && c.keyFile.trim() !== ''),
  );
}

function buildTlsFileCertificate(
  certFile: string,
  keyFile: string,
  prevCert?: Record<string, unknown>,
): Record<string, unknown> {
  const nextCert: Record<string, unknown> = prevCert ? { ...prevCert } : {};
  delete nextCert.useFile;
  delete nextCert.certificate;
  delete nextCert.key;
  nextCert.certificateFile = certFile;
  nextCert.keyFile = keyFile;
  const seconds = Number(prevCert?.ocspStapling);
  nextCert.ocspStapling =
    Number.isSafeInteger(seconds) && seconds > 0 && seconds !== LEGACY_DEFAULT_OCSP_STAPLING
      ? seconds
      : 0;
  return nextCert;
}

export function parseLimitFallbackDraft(raw: unknown): {
  draft: LimitFallbackDraft;
  hasNonZero: boolean;
} {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { draft: { ...EMPTY_LIMIT_FALLBACK }, hasNonZero: false };
  }
  const rec = raw as Record<string, unknown>;
  const after = Math.max(0, Math.trunc(Number(rec.afterBytes) || 0));
  const bps = Math.max(0, Math.trunc(Number(rec.bytesPerSec) || 0));
  const burst = Math.max(0, Math.trunc(Number(rec.burstBytesPerSec) || 0));
  return {
    draft: {
      afterBytes: String(after),
      bytesPerSec: String(bps),
      burstBytesPerSec: String(burst),
    },
    hasNonZero: after > 0 || bps > 0 || burst > 0,
  };
}

export function serializeLimitFallbackDraft(
  draft: LimitFallbackDraft,
): { afterBytes: number; bytesPerSec: number; burstBytesPerSec: number } | undefined {
  const afterBytes = Math.max(0, Math.trunc(Number(draft.afterBytes) || 0));
  const bytesPerSec = Math.max(0, Math.trunc(Number(draft.bytesPerSec) || 0));
  const burstBytesPerSec = Math.max(0, Math.trunc(Number(draft.burstBytesPerSec) || 0));
  if (afterBytes === 0 && bytesPerSec === 0 && burstBytesPerSec === 0) {
    return undefined;
  }
  return { afterBytes, bytesPerSec, burstBytesPerSec };
}

export function matchesVlessAuthBlock(
  block: { id?: string; label?: string } | undefined | null,
  authId: VlessAuthKind,
): boolean {
  if (block?.id === authId) return true;
  const label = (block?.label || '').toLowerCase().replace(/[-_\s]/g, '');
  if (authId === 'mlkem768') {
    return label.includes('mlkem768') && !label.includes('xorpub') && !label.includes('random');
  }
  if (authId === 'x25519') {
    return label.includes('x25519') && !label.includes('xorpub') && !label.includes('random');
  }
  if (authId === 'mlkem768_xorpub') return label.includes('mlkem768') && label.includes('xorpub');
  if (authId === 'mlkem768_random') return label.includes('mlkem768') && label.includes('random');
  if (authId === 'x25519_xorpub') return label.includes('x25519') && label.includes('xorpub');
  if (authId === 'x25519_random') return label.includes('x25519') && label.includes('random');
  return false;
}

export function parseJsonRecord(raw: unknown): Record<string, unknown> {
  if (!raw) return {};
  if (typeof raw === 'object' && !Array.isArray(raw)) {
    return raw as Record<string, unknown>;
  }
  if (typeof raw === 'string') {
    try {
      const parsed = JSON.parse(raw) as unknown;
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>;
      }
    } catch {
      return {};
    }
  }
  return {};
}

export function deriveChildFallbackDefaults(
  eligibleChildInbounds: SiblingInboundOption[],
  childId: number,
): Partial<FallbackDraftRow> {
  const child = eligibleChildInbounds.find((ib) => ib.id === childId);
  if (!child) return {};
  const stream = parseJsonRecord(child.streamSettings);
  const tls = parseJsonRecord(stream.tlsSettings);
  const net = typeof stream.network === 'string' ? stream.network : '';
  const sni = typeof tls.serverName === 'string' ? tls.serverName : '';
  const alpnArr = Array.isArray(tls.alpn) ? tls.alpn : [];
  const alpn = alpnArr.filter((v): v is string => typeof v === 'string').join(',');
  let path = '';
  if (net === 'ws') {
    const ws = parseJsonRecord(stream.wsSettings);
    if (typeof ws.path === 'string') path = ws.path;
  } else if (net === 'grpc') {
    const gr = parseJsonRecord(stream.grpcSettings);
    if (typeof gr.serviceName === 'string') path = gr.serviceName;
  } else if (net === 'httpupgrade') {
    const hu = parseJsonRecord(stream.httpupgradeSettings);
    if (typeof hu.path === 'string') path = hu.path;
  } else if (net === 'xhttp') {
    const xh = parseJsonRecord(stream.xhttpSettings);
    if (typeof xh.path === 'string') path = xh.path;
  }
  return { name: sni, alpn, path, xver: 0 };
}

export function parseEditingInboundDraft(
  editingRow: RawInboundRow & { id?: number },
): InboundDrawerDraft {
  const form = rawInboundToFormValues(editingRow);
  const stream = (form.streamSettings || {}) as Record<string, unknown>;
  const net = typeof stream.network === 'string' ? stream.network : 'tcp';
  const sec = typeof stream.security === 'string' ? stream.security : 'none';
  const ws = (stream.wsSettings || {}) as Record<string, unknown>;
  const gr = (stream.grpcSettings || {}) as Record<string, unknown>;
  const rl = (stream.realitySettings || {}) as Record<string, unknown>;
  const rlSub = (rl.settings || {}) as Record<string, unknown>;
  const upParsed = parseLimitFallbackDraft(rl.limitFallbackUpload);
  const downParsed = parseLimitFallbackDraft(rl.limitFallbackDownload);
  const tls = (stream.tlsSettings || {}) as Record<string, unknown>;
  const tlsSub = parseJsonRecord(tls.settings);
  const certs = Array.isArray(tls.certificates)
    ? (tls.certificates as Array<Record<string, unknown>>)
    : [];
  const primaryFileCert = findPrimaryFileCert(certs) ?? certs[0];
  const settingsObj = (form.settings || {}) as Record<string, unknown>;
  const decVal =
    typeof settingsObj.decryption === 'string' && settingsObj.decryption.trim()
      ? settingsObj.decryption.trim()
      : 'none';
  const encVal =
    typeof settingsObj.encryption === 'string' && settingsObj.encryption.trim()
      ? settingsObj.encryption.trim()
      : 'none';

  let ssMethod: string | undefined;
  let ssPassword: string | undefined;
  if (form.protocol === 'shadowsocks') {
    const m =
      typeof settingsObj.method === 'string' ? settingsObj.method : '2022-blake3-aes-256-gcm';
    ssMethod = m;
    ssPassword =
      typeof settingsObj.password === 'string' && settingsObj.password
        ? settingsObj.password
        : RandomUtil.randomShadowsocksPassword(m);
  }

  return {
    step: 0,
    remark: form.remark || '',
    enable: form.enable,
    protocol: form.protocol || 'vless',
    listen: form.listen || '',
    port: String(form.port || 443),
    network: net,
    security: sec,
    vlessDecryption: decVal,
    vlessEncryption: encVal,
    vlessAuthPick: vlessEncryptionAuthKind(encVal) ?? 'x25519',
    wsPath: typeof ws.path === 'string' ? ws.path : '/',
    wsHost: typeof ws.host === 'string' ? ws.host : '',
    grpcServiceName: typeof gr.serviceName === 'string' ? gr.serviceName : '',
    httpUpgradeDraft: parseHttpUpgradeTransportDraft(stream),
    xhttpDraft: parseXhttpTransportDraft(stream),
    hysteriaDraft: parseHysteriaTransportDraft(stream),
    realityTarget:
      typeof rl.target === 'string' && rl.target ? rl.target : DEFAULT_REALITY_TARGET,
    realityServerNames:
      Array.isArray(rl.serverNames) && rl.serverNames.length > 0
        ? rl.serverNames.join(',')
        : DEFAULT_REALITY_HOST,
    realityPrivateKey: typeof rl.privateKey === 'string' ? rl.privateKey : '',
    realityPublicKey: typeof rlSub.publicKey === 'string' ? rlSub.publicKey : '',
    realityShortIds: Array.isArray(rl.shortIds)
      ? rl.shortIds.join(',')
      : RandomUtil.randomShortIds(),
    realityFingerprint: coerceRealityFingerprint(rlSub.fingerprint ?? rl.fingerprint),
    limitFallbackUpload: upParsed.draft,
    limitFallbackDownload: downParsed.draft,
    limitFallbackOpen: upParsed.hasNonZero || downParsed.hasNonZero,
    tlsServerName: typeof tls.serverName === 'string' ? tls.serverName : '',
    tlsCertFile:
      typeof primaryFileCert?.certificateFile === 'string'
        ? primaryFileCert.certificateFile
        : '',
    tlsKeyFile:
      typeof primaryFileCert?.keyFile === 'string' ? primaryFileCert.keyFile : '',
    tlsFingerprint: coerceTlsFingerprint(tlsSub.fingerprint ?? tls.fingerprint),
    tlsCertPin: Array.isArray(tlsSub.pinnedPeerCertSha256)
      ? tlsSub.pinnedPeerCertSha256.filter((x): x is string => typeof x === 'string').join(',')
      : '',
    tlsVerifyCertByName:
      typeof tlsSub.verifyPeerCertByName === 'string' ? tlsSub.verifyPeerCertByName : '',
    ssMethod,
    ssPassword,
    sniffingEnabled: form.sniffing?.enabled ?? false,
    shareAddrStrategy:
      form.shareAddrStrategy === 'listen' || form.shareAddrStrategy === 'custom'
        ? form.shareAddrStrategy
        : 'node',
    shareAddr: form.shareAddr || '',
    forceDirectSub: Boolean(form.forceDirectSub),
  };
}

export function createNewInboundDraft(
  realityPreset?: RealityPresetSelection | null,
): InboundDrawerDraft {
  return {
    step: realityPreset ? 2 : 0,
    remark: '',
    enable: true,
    protocol: 'vless',
    listen: '',
    port: String(RandomUtil.randomInteger(10000, 55000)),
    network: 'tcp',
    security: 'reality',
    vlessDecryption: 'none',
    vlessEncryption: 'none',
    vlessAuthPick: 'x25519',
    wsPath: `/${RandomUtil.randomLowerAndNum(8)}`,
    wsHost: '',
    grpcServiceName: RandomUtil.randomLowerAndNum(8),
    httpUpgradeDraft: createDefaultHttpUpgradeDraft(`/${RandomUtil.randomLowerAndNum(8)}`),
    xhttpDraft: createDefaultXhttpDraft(`/${RandomUtil.randomLowerAndNum(8)}`),
    hysteriaDraft: createDefaultHysteriaDraft(),
    realityTarget: realityPreset?.target || DEFAULT_REALITY_TARGET,
    realityServerNames:
      realityPreset?.serverNames && realityPreset.serverNames.length > 0
        ? realityPreset.serverNames.join(',')
        : DEFAULT_REALITY_HOST,
    realityPrivateKey: '',
    realityPublicKey: '',
    realityShortIds: RandomUtil.randomShortIds(),
    realityFingerprint: 'chrome',
    limitFallbackUpload: { ...EMPTY_LIMIT_FALLBACK },
    limitFallbackDownload: { ...EMPTY_LIMIT_FALLBACK },
    limitFallbackOpen: false,
    tlsServerName: '',
    tlsCertFile: '',
    tlsKeyFile: '',
    tlsFingerprint: 'chrome',
    tlsCertPin: '',
    tlsVerifyCertByName: '',
    ssMethod: '2022-blake3-aes-256-gcm',
    ssPassword: RandomUtil.randomShadowsocksPassword('2022-blake3-aes-256-gcm'),
    sniffingEnabled: false,
    shareAddrStrategy: 'node',
    shareAddr: '',
    forceDirectSub: false,
  };
}

export function buildInboundWirePayload(input: InboundWireBuildInput): InboundWireBuildResult {
  const portNum = Math.trunc(Number(input.port) || 0);
  if (portNum < 1 || portNum > 65535) {
    return { ok: false, error: '端口号必须在 1–65535 之间', step: 0 };
  }

  const effectiveSec =
    input.protocol === 'shadowsocks'
      ? 'none'
      : input.protocol === 'hysteria'
        ? 'tls'
        : input.security;

  if (
    effectiveSec === 'reality' &&
    (!input.realityPrivateKey.trim() || !input.realityPublicKey.trim())
  ) {
    return { ok: false, error: 'REALITY 安全模式需要填写或一键生成私钥与公钥', step: 2 };
  }

  const activeFallbacks = input.fallbacks.filter(
    (r) => (r.childId && r.childId > 0) || r.dest.trim() !== '',
  );

  if (input.hasVlessDecryption && activeFallbacks.length > 0) {
    return {
      ok: false,
      error:
        'VLESS ENC 服务端解密不能与 Fallbacks 回落同时启用，请先删除回落规则或清空 ENC 解密密钥',
      step: 0,
    };
  }

  if (activeFallbacks.length > 0 && !input.canHostFallbacks) {
    return {
      ok: false,
      error: 'Fallbacks 回落仅支持 VLESS / Trojan 搭配 TCP 传输与 TLS / REALITY 安全模式',
      step: 0,
    };
  }

  const baseForm =
    input.isEdit && input.editingRow
      ? rawInboundToFormValues(input.editingRow)
      : rawInboundToFormValues({
          protocol: input.protocol,
          port: portNum,
          listen: input.listen.trim(),
          remark: input.remark.trim(),
          enable: input.enable,
          nodeId: input.nodeId,
          settings: createDefaultInboundSettings(input.protocol) ?? {},
        });

  let nextSettings: Record<string, unknown>;
  if (input.isEdit && input.editingRow && input.editingRow.protocol === input.protocol) {
    nextSettings = { ...((baseForm.settings || {}) as Record<string, unknown>) };
  } else {
    nextSettings = {
      ...((createDefaultInboundSettings(input.protocol) ?? {}) as Record<string, unknown>),
    };
  }

  if (input.protocol === 'vless') {
    nextSettings.decryption = input.vlessDecryption.trim() || 'none';
    nextSettings.encryption = input.vlessEncryption.trim() || 'none';
    delete nextSettings.fallbacks;
  } else if (input.protocol === 'trojan') {
    delete nextSettings.fallbacks;
  } else if (input.protocol === 'shadowsocks') {
    nextSettings.method = input.ssMethod;
    nextSettings.password =
      input.ssPassword.trim() || RandomUtil.randomShadowsocksPassword(input.ssMethod);
    nextSettings.network = 'tcp,udp';
  }

  const effectiveNet = input.protocol === 'hysteria' ? 'hysteria' : input.network;

  if (effectiveNet === 'hysteria') {
    const hyErr = validateHysteriaTransportDraft(input.hysteriaDraft);
    if (hyErr) {
      return { ok: false, error: hyErr, step: 1 };
    }
  } else if (effectiveNet === 'xhttp') {
    const xhErr = validateXhttpTransportDraft(input.xhttpDraft);
    if (xhErr) {
      return { ok: false, error: xhErr, step: 1 };
    }
  }

  const streamSeed = fillStreamDefaults({
    ...((baseForm.streamSettings || {}) as Record<string, unknown>),
    network: effectiveNet,
    security: effectiveSec,
  });

  if (effectiveNet === 'hysteria') {
    applyHysteriaTransportDraft(streamSeed, input.hysteriaDraft);
  } else if (effectiveNet === 'ws') {
    streamSeed.wsSettings = {
      ...((streamSeed.wsSettings || {}) as Record<string, unknown>),
      path: input.wsPath.trim() || '/',
      host: input.wsHost.trim(),
    };
  } else if (effectiveNet === 'xhttp') {
    applyXhttpTransportDraft(streamSeed, input.xhttpDraft);
  } else if (effectiveNet === 'grpc') {
    streamSeed.grpcSettings = {
      ...((streamSeed.grpcSettings || {}) as Record<string, unknown>),
      serviceName: input.grpcServiceName.trim(),
    };
  } else if (effectiveNet === 'httpupgrade') {
    applyHttpUpgradeTransportDraft(streamSeed, input.httpUpgradeDraft);
  }

  if (effectiveSec === 'reality') {
    const prevReality = parseJsonRecord(streamSeed.realitySettings);
    const prevRealitySub = parseJsonRecord(prevReality.settings);
    const names = input.realityServerNames
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
    const sids = input.realityShortIds
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
    const effectiveTarget = input.realityTarget.trim() || DEFAULT_REALITY_TARGET;
    const mergedNames = mergeRealityTargetServerNames(effectiveTarget, names);
    const nextReality: Record<string, unknown> = {
      show: typeof prevReality.show === 'boolean' ? prevReality.show : false,
      xver: typeof prevReality.xver === 'number' ? prevReality.xver : 0,
      ...prevReality,
      target: effectiveTarget,
      serverNames: mergedNames.length > 0 ? mergedNames : [DEFAULT_REALITY_HOST],
      privateKey: input.realityPrivateKey.trim(),
      minClientVer: typeof prevReality.minClientVer === 'string' ? prevReality.minClientVer : '',
      maxClientVer: typeof prevReality.maxClientVer === 'string' ? prevReality.maxClientVer : '',
      maxTimediff: typeof prevReality.maxTimediff === 'number' ? prevReality.maxTimediff : 0,
      shortIds: sids.length > 0 ? sids : [''],
      mldsa65Seed: typeof prevReality.mldsa65Seed === 'string' ? prevReality.mldsa65Seed : '',
      settings: {
        serverName: '',
        spiderX: '/',
        mldsa65Verify: '',
        ...prevRealitySub,
        fingerprint: input.realityFingerprint || 'chrome',
        publicKey: input.realityPublicKey.trim(),
      },
    };
    const upLimit = serializeLimitFallbackDraft(input.limitFallbackUpload);
    const downLimit = serializeLimitFallbackDraft(input.limitFallbackDownload);
    if (upLimit) {
      nextReality.limitFallbackUpload = upLimit;
    } else {
      delete nextReality.limitFallbackUpload;
    }
    if (downLimit) {
      nextReality.limitFallbackDownload = downLimit;
    } else {
      delete nextReality.limitFallbackDownload;
    }
    streamSeed.realitySettings = nextReality;
  } else if (effectiveSec === 'tls') {
    const prevTls = parseJsonRecord(streamSeed.tlsSettings);
    const prevTlsSub = parseJsonRecord(prevTls.settings);
    const rawTls = parseJsonRecord(parseJsonRecord(baseForm.streamSettings).tlsSettings);
    const certs = Array.isArray(rawTls.certificates)
      ? (rawTls.certificates as Array<Record<string, unknown>>)
      : [];
    const primary = findPrimaryFileCert(certs);
    const certificates = certs.filter((cert) => cert !== primary);
    const file = input.tlsCertFile.trim();
    const key = input.tlsKeyFile.trim();
    if (file || key) {
      certificates.splice(primary ? certs.indexOf(primary) : 0, 0, buildTlsFileCertificate(file, key, primary));
    }
    const pins = input.tlsCertPin
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    streamSeed.tlsSettings = {
      ...prevTls,
      serverName: input.tlsServerName.trim(),
      alpn: input.protocol === 'hysteria' ? ['h3'] : ['h2', 'http/1.1'],
      certificates,
      settings: {
        echConfigList: '',
        ...prevTlsSub,
        fingerprint: input.tlsFingerprint,
        pinnedPeerCertSha256: pins,
        verifyPeerCertByName: input.tlsVerifyCertByName.trim(),
      },
    };
  }

  if (
    input.protocol === 'vless' &&
    Array.isArray(nextSettings.clients) &&
    !canEnableTlsFlow({
      protocol: input.protocol,
      settings: nextSettings as { encryption?: string; decryption?: string },
      streamSettings: streamSeed as { network?: string; security?: string },
    })
  ) {
    nextSettings.clients = (nextSettings.clients as Array<Record<string, unknown>>).map((c) => {
      if (!c || typeof c !== 'object') return c;
      if (!c.flow) return c;
      return { ...c, flow: '' };
    });
  }

  const finalForm = rawInboundToFormValues({
    ...baseForm,
    remark: input.remark.trim(),
    enable: input.enable,
    listen: input.listen.trim(),
    port: portNum,
    protocol: input.protocol,
    nodeId: input.nodeId,
    tag: composeInboundTag({
      port: portNum,
      nodeId: input.isLocalNode ? null : input.nodeId,
      protocol: input.protocol,
      streamSettings: streamSeed,
      settings: nextSettings,
    }),
    shareAddrStrategy: input.shareAddrStrategy,
    shareAddr: input.shareAddrStrategy === 'custom' ? input.shareAddr.trim() : '',
    forceDirectSub: input.forceDirectSub,
    settings: nextSettings,
    streamSettings: streamSeed,
    sniffing: {
      enabled: input.sniffingEnabled,
      destOverride: ['http', 'tls', 'quic', 'fakedns'],
      metadataOnly: false,
      routeOnly: false,
      ipsExcluded: [],
      domainsExcluded: [],
    },
  });
  const wire = formValuesToWirePayload(finalForm);

  const shouldSyncFallbacks =
    (input.protocol === 'vless' || input.protocol === 'trojan') &&
    (activeFallbacks.length > 0 || input.hadStoredFallbacks);

  const fallbackPayload: FallbackSyncPayload = {
    fallbacks: activeFallbacks.map((item, idx) => ({
      childId: item.childId ?? 0,
      name: item.name.trim(),
      alpn: item.alpn.trim(),
      path: item.path.trim(),
      dest: item.dest.trim(),
      xver: Math.max(0, Math.min(2, Math.trunc(Number(item.xver) || 0))),
      sortOrder: idx,
    })),
  };

  return {
    ok: true,
    wire,
    activeFallbacks,
    shouldSyncFallbacks,
    fallbackPayload,
  };
}
