import { HttpUtil } from '@/utils';
import type { ClientRecord, InboundOption } from '@/schemas/client';
import { InboundDetailSchema } from '@/schemas/inbound';
import type { Forward, ForwardShareLink } from '@/generated/zod';
import { inboundFromDb } from '@/lib/xray/inbound-from-db';
import { formatUrlHost, genAllLinks, getInboundClients, preferPublicHost } from '@/lib/xray/inbound-link';

export interface BuildClientSubUrlOptions {
  subPath?: string;
  webDomain?: string;
  subNoPort?: boolean;
  subURI?: string;
  publicBaseURL?: string;
}

export function buildClientSubUrl(
  subId: string | undefined,
  opts?: BuildClientSubUrlOptions,
): string {
  const token = (subId ?? '').trim();
  if (!token) return '';
  const cleanPath = (opts?.subPath || 's').trim().replace(/^\/+|\/+$/g, '') || 's';
  const encodedToken = encodeURIComponent(token);

  const customBase = (opts?.subURI ?? '').trim().replace(/\/+$/, '');
  if (customBase) {
    try {
      const parsed = new URL(customBase);
      if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
        const trimmedPath = parsed.pathname.replace(/\/+$/, '');
        const suffix = `/${cleanPath}`;
        const hasPathAlready = trimmedPath === suffix || trimmedPath.endsWith(suffix);
        return hasPathAlready
          ? `${customBase}/${encodedToken}`
          : `${customBase}/${cleanPath}/${encodedToken}`;
      }
    } catch {
      void 0;
    }
  }

  const publicBase = (opts?.publicBaseURL ?? '').trim().replace(/\/+$/, '');
  if (publicBase) {
    try {
      const parsed = new URL(publicBase);
      if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
        return `${parsed.origin}/${cleanPath}/${encodedToken}`;
      }
    } catch {
      void 0;
    }
  }

  const host = preferPublicHost(window.location.hostname, opts?.webDomain || '');
  const authorityHost = formatUrlHost(host);
  const portPart = !opts?.subNoPort && window.location.port ? `:${window.location.port}` : '';
  return `${window.location.protocol}//${authorityHost}${portPart}/${cleanPath}/${encodedToken}`;
}

export async function loadClientShareLinks(
  client: ClientRecord,
  inboundsById: Record<number, InboundOption>,
): Promise<string[]> {
  const inboundIds = client.inboundIds ?? [];
  const attachedSet = new Set(inboundIds);
  const configuredRelayInboundIds = new Set<number>();
  const relayLinksByInbound = new Map<number, string[]>();

  if (attachedSet.size > 0) {
    const fwdMsg = await HttpUtil.get<Forward[]>('/panel/api/forwards/list', undefined, {
      silent: true,
    }).catch(() => null);
    if (!fwdMsg?.success || !Array.isArray(fwdMsg.obj)) {
      return [];
    }
    {
      const applicableById = new Map<number, Forward>();
      for (const f of fwdMsg.obj) {
        if (f.clientId == null || f.clientId <= 0 || f.clientId === client.id) {
          applicableById.set(f.id, f);
        }
      }

      interface ResolvedChain {
        entry: Forward;
        hops: Forward[];
        terminalInboundId: number;
      }

      const resolvedChains: ResolvedChain[] = [];
      const hasApplicableUpstream = new Set<number>();

      for (const f of applicableById.values()) {
        const hops: Forward[] = [];
        const visited = new Set<number>();
        let curr: Forward | undefined = f;
        let terminalInboundId = 0;
        for (let depth = 0; depth < 16 && curr; depth += 1) {
          if (visited.has(curr.id)) {
            terminalInboundId = 0;
            break;
          }
          visited.add(curr.id);
          hops.push(curr);
          if (curr.targetInboundId != null && curr.targetInboundId > 0) {
            if (attachedSet.has(curr.targetInboundId)) {
              terminalInboundId = curr.targetInboundId;
            }
            break;
          }
          if (curr.targetForwardId != null && curr.targetForwardId > 0) {
            curr = applicableById.get(curr.targetForwardId);
            continue;
          }
          break;
        }
        if (terminalInboundId <= 0) continue;
        configuredRelayInboundIds.add(terminalInboundId);
        for (let i = 1; i < hops.length; i += 1) {
          hasApplicableUpstream.add(hops[i].id);
        }
        resolvedChains.push({ entry: f, hops, terminalInboundId });
      }

      const exportableChains = resolvedChains.filter(
        (c) =>
          (!hasApplicableUpstream.has(c.entry.id) || Boolean(c.entry.forceDirectSub)) &&
          c.hops.every((h) => h.enable && !h.autoDisabled),
      );

      const resolvedForwards = await Promise.all(
        exportableChains.map(async (c) => {
          const res = await HttpUtil.get<ForwardShareLink[]>(
            `/panel/api/forwards/links/${c.entry.id}`,
            undefined,
            { silent: true },
          ).catch(() => null);
          if (!res?.success || !Array.isArray(res.obj)) {
            return null;
          }
          const urls = res.obj
            .filter((item) => item.clientEmail.toLowerCase() === client.email.toLowerCase())
            .map((item) => item.link)
            .filter(Boolean);
          return { inboundId: c.terminalInboundId, urls };
        }),
      );
      for (const entry of resolvedForwards) {
        if (!entry) continue;
        const existing = relayLinksByInbound.get(entry.inboundId) ?? [];
        relayLinksByInbound.set(entry.inboundId, [...existing, ...entry.urls]);
      }
    }
  }

  const orderedBatches = await Promise.all(
    inboundIds.map(async (id) => {
      const relayUrls = relayLinksByInbound.get(id) ?? [];
      const hasRelay = configuredRelayInboundIds.has(id);
      const option = inboundsById[id];
      if (hasRelay && !option?.forceDirectSub) {
        return relayUrls;
      }
      const msg = await HttpUtil.get(`/panel/api/inbounds/get/${id}`, undefined, { silent: true });
      if (!msg?.success || !msg.obj) return relayUrls;
      const parsed = InboundDetailSchema.safeParse(msg.obj);
      if (!parsed.success) return relayUrls;
      if (hasRelay && !parsed.data.forceDirectSub) {
        return relayUrls;
      }

      const inbound = inboundFromDb(parsed.data as unknown as Parameters<typeof inboundFromDb>[0]);
      const attached = getInboundClients(inbound)?.find((entry) => entry.email === client.email);
      if (!attached) return relayUrls;

      const fallbackHostname = preferPublicHost(window.location.hostname, '');
      const directUrls = genAllLinks({
        inbound,
        remark: typeof parsed.data.remark === 'string' ? parsed.data.remark : '',
        client: attached,
        hostOverride: option?.nodeAddress || '',
        fallbackHostname,
      })
        .map((entry) => entry.link)
        .filter(Boolean);
      return [...directUrls, ...relayUrls];
    }),
  );

  return [...new Set(orderedBatches.flat())];
}
