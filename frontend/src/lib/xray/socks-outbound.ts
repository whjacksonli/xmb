import type { SocksOutboundFormSettings } from '@/schemas/forms/outbound-form';

export type SocksOutboundInspection =
  | {
      kind: 'flat' | 'legacy_convertible';
      fields: SocksOutboundFormSettings;
      preservedSettings: Record<string, unknown>;
    }
  | {
      kind: 'legacy_complex';
      reason: 'multiple_servers' | 'multiple_users' | 'invalid';
      serverCount: number;
      userCount: number;
      firstAddress: string;
      firstPort: number | null;
      message: string;
    };

export type NormalizeSocksOutboundResult<T extends Record<string, unknown>> =
  | { ok: true; outbound: T }
  | { ok: false; error: string; outbound: T };

function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

function parseValidPort(value: unknown): number | null {
  const num =
    typeof value === 'number'
      ? value
      : typeof value === 'string' && value.trim() !== ''
        ? Number(value)
        : NaN;
  if (!Number.isInteger(num) || num < 1 || num > 65535) return null;
  return num;
}

export function inspectSocksOutboundSettings(rawSettings: unknown): SocksOutboundInspection {
  const settings = asRecord(rawSettings);
  const legacy = 'servers' in settings;
  const servers = Array.isArray(settings.servers) ? settings.servers : [];
  const server = legacy ? asRecord(servers[0]) : settings;
  const users = Array.isArray(server.users) ? server.users : [];
  const invalid = (
    message: string,
    reason: 'multiple_servers' | 'multiple_users' | 'invalid' = 'invalid',
  ): SocksOutboundInspection => ({
    kind: 'legacy_complex',
    reason,
    serverCount: servers.length,
    userCount: users.length,
    firstAddress: typeof server.address === 'string' ? server.address : '',
    firstPort: parseValidPort(server.port),
    message,
  });

  const preservedSettings = { ...settings };
  if (legacy) {
    if (servers.length > 1) {
      return invalid(`包含 ${servers.length} 个旧版 SOCKS5 服务器，请在 JSON 源码中拆分出站`, 'multiple_servers');
    }
    if (users.length > 1) {
      return invalid(`包含 ${users.length} 个旧版 SOCKS5 认证账号，请在 JSON 源码中选择一个账号`, 'multiple_users');
    }
    if (typeof server.address !== 'string' || !server.address.trim() || !parseValidPort(server.port)) {
      return invalid('缺少有效的服务器地址或端口，请检查 JSON 源码');
    }
    if (server.users != null && !Array.isArray(server.users)) {
      return invalid('的认证账号格式无效，请检查 JSON 源码');
    }
    const account = asRecord(users[0]);
    if (users.length && account !== users[0]) {
      return invalid('的认证账号格式无效，请检查 JSON 源码');
    }
    delete preservedSettings.servers;
    if (['address', 'port', 'user', 'pass', 'users'].some((key) => key in preservedSettings)) {
      return invalid('的新旧字段冲突，请检查 JSON 源码');
    }
    const endpoint = { ...server };
    delete endpoint.users;
    for (const fields of [endpoint, account]) {
      for (const [key, value] of Object.entries(fields)) {
        if (key in preservedSettings || key === 'servers' || key === 'users') {
          return invalid('的新旧字段冲突，请检查 JSON 源码');
        }
        preservedSettings[key] = value;
      }
    }
  }
  const { address, port, user, pass, ...extras } = preservedSettings;
  if ((user != null && typeof user !== 'string') || (pass != null && typeof pass !== 'string')) {
    return invalid('的用户名和密码必须是字符串，请检查 JSON 源码');
  }
  return {
    kind: legacy ? 'legacy_convertible' : 'flat',
    fields: {
      address: typeof address === 'string' ? address : '',
      port: parseValidPort(port) ?? 1080,
      user: typeof user === 'string' ? user : '',
      pass: typeof pass === 'string' ? pass : '',
    },
    preservedSettings: extras,
  };
}

export function buildFlatSocksSettings(
  fields: SocksOutboundFormSettings,
  preservedSettings: Record<string, unknown> = {},
): Record<string, unknown> {
  const { address, port, user, pass } = fields;
  return {
    ...preservedSettings,
    address: address.trim(),
    port,
    ...(user ? { user } : {}),
    ...(pass ? { pass } : {}),
  };
}

export function normalizeSocksOutboundRecord<
  T extends Record<string, unknown> & { tag?: string; protocol?: string; settings?: unknown },
>(outbound: T): NormalizeSocksOutboundResult<T> {
  if (outbound.protocol !== 'socks') {
    return { ok: true, outbound };
  }
  const inspection = inspectSocksOutboundSettings(outbound.settings);
  if (inspection.kind === 'legacy_complex') {
    const label = outbound.tag?.trim() || 'socks';
    return {
      ok: false,
      error: `出站「${label}」${inspection.message}`,
      outbound,
    };
  }
  if (inspection.kind === 'flat') {
    return { ok: true, outbound };
  }
  return {
    ok: true,
    outbound: {
      ...outbound,
      settings: buildFlatSocksSettings(inspection.fields, inspection.preservedSettings),
    },
  };
}

export function summarizeSocksOutboundEndpoint(rawSettings: unknown): string {
  const inspection = inspectSocksOutboundSettings(rawSettings);
  if (inspection.kind === 'legacy_complex') {
    const head = inspection.firstAddress
      ? `${inspection.firstAddress}:${inspection.firstPort ?? ''}`
      : 'SOCKS';
    if (inspection.reason === 'invalid') return '请检查 SOCKS5 配置';
    if (inspection.reason === 'multiple_servers') {
      return `${head} 等 ${inspection.serverCount} 个服务器（旧格式需手动调整）`;
    }
    return `${head} · ${inspection.userCount} 个认证账号（旧格式需手动调整）`;
  }
  if (inspection.fields.address) {
    return `${inspection.fields.address}:${inspection.fields.port}`;
  }
  return 'SOCKS';
}
