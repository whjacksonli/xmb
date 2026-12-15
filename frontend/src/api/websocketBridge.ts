import { useEffect } from 'react';
import { useQueryClient } from '@tanstack/react-query';

import { getSharedWebSocketClient } from '@/api/websocket';
import { keys } from '@/api/queryKeys';
import { isRecentLocalInvalidate } from '@/api/invalidationTracker';
import type { Forward, ForwardProbeSnapshot, PanelAlert } from '@/generated/zod';
import type { ClientPageResponse, ClientTraffic } from '@/schemas/client';

type Handler = (payload: unknown) => void;

let invalidateTimer: number | null = null;

export function useWebSocketBridge() {
  const queryClient = useQueryClient();

  useEffect(() => {
    const client = getSharedWebSocketClient();

    const onInvalidate: Handler = (payload) => {
      const p = payload as { type?: string } | undefined;
      if (
        !p ||
        (p.type !== 'inbounds' &&
          p.type !== 'clients' &&
          p.type !== 'forwards' &&
          p.type !== 'alerts')
      ) {
        return;
      }
      if (invalidateTimer != null) clearTimeout(invalidateTimer);
      invalidateTimer = window.setTimeout(() => {
        invalidateTimer = null;
        if (isRecentLocalInvalidate()) return;
        if (p.type === 'inbounds') {
          void queryClient.invalidateQueries({ queryKey: ['inbounds'] });
        } else if (p.type === 'forwards') {
          void queryClient.invalidateQueries({ queryKey: keys.forwards.root() });
        } else if (p.type === 'alerts') {
          void queryClient.invalidateQueries({ queryKey: keys.alerts.root() });
        } else {
          void queryClient.invalidateQueries({ queryKey: ['clients'] });
        }
      }, 200);
    };

    const onOutbounds: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.xray.outboundsTraffic(), payload);
    };

    const onNodes: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.nodes.list(), payload);
    };

    const onInbounds: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.inbounds.slim(), payload);
      void queryClient.invalidateQueries({ queryKey: keys.inbounds.options() });
      void queryClient.invalidateQueries({ queryKey: ['inbounds', 'node'] });
    };

    const onTraffic: Handler = (payload) => {
      if (!payload || typeof payload !== 'object') return;
      const p = payload as { onlineClients?: unknown };
      if (!Array.isArray(p.onlineClients)) return;
      const onlineList = p.onlineClients.filter((e): e is string => typeof e === 'string');
      queryClient.setQueryData(keys.clients.onlines(), onlineList);
      queryClient.setQueriesData<ClientPageResponse>({ queryKey: ['clients', 'list'] }, (prev) => {
        if (!prev || !prev.summary) return prev;
        const disabledOnPage = new Set<string>();
        for (const item of prev.items) {
          if (item && item.enable === false) {
            disabledOnPage.add(item.email);
          }
        }
        const deactiveSet = new Set(prev.summary.deactive ?? []);
        const nextOnline = onlineList.filter(
          (em) => !disabledOnPage.has(em) && !deactiveSet.has(em),
        );
        return {
          ...prev,
          summary: {
            ...prev.summary,
            online: nextOnline,
          },
        };
      });
    };

    const onClientStats: Handler = (payload) => {
      if (!payload || typeof payload !== 'object') return;
      const p = payload as {
        clients?: Array<ClientTraffic & { email?: string }>;
      };
      if (!Array.isArray(p.clients) || p.clients.length === 0) return;
      const byEmail = new Map<string, ClientTraffic>();
      for (const row of p.clients) {
        if (row && typeof row.email === 'string' && row.email) {
          byEmail.set(row.email, row);
        }
      }
      if (byEmail.size === 0) return;
      queryClient.setQueriesData<ClientPageResponse>({ queryKey: ['clients', 'list'] }, (prev) => {
        if (!prev) return prev;
        let touched = false;
        const nextItems = prev.items.map((row) => {
          const upd = byEmail.get(row.email);
          if (!upd) return row;
          touched = true;
          const merged: ClientTraffic = { ...(row.traffic ?? {}) };
          if (typeof upd.up === 'number') merged.up = upd.up;
          if (typeof upd.down === 'number') merged.down = upd.down;
          if (typeof upd.total === 'number') merged.total = upd.total;
          if (typeof upd.expiryTime === 'number') merged.expiryTime = upd.expiryTime;
          if (typeof upd.enable === 'boolean') merged.enable = upd.enable;
          if (typeof upd.lastOnline === 'number') merged.lastOnline = upd.lastOnline;
          return { ...row, traffic: merged };
        });
        return touched ? { ...prev, items: nextItems } : prev;
      });
    };

    const onForwards: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.forwards.list(), payload as Forward[]);
    };

    const onAlerts: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      queryClient.setQueryData(keys.alerts.list(), payload as PanelAlert[]);
    };

    const onForwardProbes: Handler = (payload) => {
      if (!Array.isArray(payload)) return;
      const snaps = payload as ForwardProbeSnapshot[];
      if (snaps.length === 0) return;
      const snapById = new Map<number, ForwardProbeSnapshot>();
      for (const s of snaps) {
        if (s && typeof s.forwardId === 'number') {
          snapById.set(s.forwardId, s);
        }
      }
      queryClient.setQueryData<Forward[]>(keys.forwards.list(), (prev) => {
        if (!Array.isArray(prev)) return prev;
        return prev.map((f) => {
          const hit = snapById.get(f.id);
          if (!hit) return f;
          return {
            ...f,
            latencyMs: hit.latencyMs,
            lossPct: hit.lossPct,
            consecutiveFails: hit.consecutiveFails,
            probeSamples: hit.probeSamples ?? [],
          };
        });
      });
    };

    client.on('invalidate', onInvalidate);
    client.on('outbounds', onOutbounds);
    client.on('nodes', onNodes);
    client.on('inbounds', onInbounds);
    client.on('forwards', onForwards);
    client.on('forward_probes', onForwardProbes);
    client.on('alerts', onAlerts);
    client.on('traffic', onTraffic);
    client.on('client_stats', onClientStats);
    client.connect();

    return () => {
      client.off('invalidate', onInvalidate);
      client.off('outbounds', onOutbounds);
      client.off('nodes', onNodes);
      client.off('inbounds', onInbounds);
      client.off('forwards', onForwards);
      client.off('forward_probes', onForwardProbes);
      client.off('alerts', onAlerts);
      client.off('traffic', onTraffic);
      client.off('client_stats', onClientStats);
      if (invalidateTimer != null) {
        clearTimeout(invalidateTimer);
        invalidateTimer = null;
      }
    };
  }, [queryClient]);
}
