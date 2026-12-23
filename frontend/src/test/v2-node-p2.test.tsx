import { describe, expect, it, vi, beforeEach } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { EXAMPLES } from '@/generated/examples';
import type { Node } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { NodeRoutingTab } from '@/features/nodes/NodeRoutingTab';
import { NodeRealityTab } from '@/features/nodes/NodeRealityTab';
import { createNewInboundDraft, parseEditingInboundDraft } from '@/features/nodes/inboundDrawerForm';
import { NodeAgentLogsTab } from '@/features/nodes/NodeAgentLogsTab';

const mockNode: Node = {
  ...(EXAMPLES.Node as Node),
  id: 12,
  name: 'JP-Tokyo-01',
  mode: 'agent',
  role: 'landing',
  status: 'online',
  enable: true,
  remoteIp: '203.0.113.12',
  xrayVersion: '26.6.27',
  agentVersion: 'v2.0.0',
  appliedRev: 5,
  configRev: 5,
};

describe('XMB v2 P2 node workbench tabs', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('loads node xraySettings, applies AI SOCKS5 template, and tests outbound from node', async () => {
    vi.spyOn(HttpUtil, 'get').mockResolvedValue({
      success: true,
      msg: '',
      obj: {
        nodeId: 12,
        outbounds: [
          { tag: 'socks-ai', protocol: 'socks', settings: { servers: [{ address: '198.51.100.8', port: 1080 }] } },
          { tag: 'direct', protocol: 'freedom' },
          { tag: 'blocked', protocol: 'blackhole' },
        ],
        routing: {
          domainStrategy: 'AsIs',
          rules: [{ type: 'field', ip: ['geoip:private'], outboundTag: 'blocked' }],
        },
        dns: null,
        updatedAt: 1700000000,
      },
    });

    const postSpy = vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string) => {
      if (url.includes('/testOutbound/12')) {
        return {
          success: true,
          msg: '',
          obj: {
            ok: true,
            latencyMs: 68,
            status: 204,
            egressIp: '198.51.100.8',
            country: 'US',
          },
        };
      }
      return { success: true, msg: 'ok', obj: { synced: true, configRev: 6 } };
    });

    renderWithProviders(
      <NodeRoutingTab nodeId={12} isLocalNode={false} onSynced={() => {}} />,
    );

    await waitFor(() => {
      expect(screen.getByText('socks-ai')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: 'AI 走 SOCKS5' }));
    expect(screen.getByText('AI 服务分流')).toBeTruthy();

    const probeButtons = screen.getAllByRole('button', { name: /从本节点测试/ });
    fireEvent.click(probeButtons[0]);

    await waitFor(() => {
      expect(screen.getByText(/68 ms/)).toBeTruthy();
      expect(screen.getByText(/出口 198\.51\.100\.8 \(US\)/)).toBeTruthy();
    });
    expect(postSpy).toHaveBeenCalled();
  });

  it('defaults new REALITY inbounds to the first preset and preserves saved targets', () => {
    expect(createNewInboundDraft()).toMatchObject({
      realityTarget: 'www.cloudflare.com:443',
      realityServerNames: 'www.cloudflare.com',
    });
    const draft = parseEditingInboundDraft({
      protocol: 'vless',
      streamSettings: {
        security: 'reality',
        realitySettings: { target: 'www.microsoft.com:443', serverNames: ['www.microsoft.com'] },
      },
    });
    expect(draft.realityTarget).toBe('www.microsoft.com:443');
    expect(draft.realityServerNames).toBe('www.microsoft.com');
  });

  it('excludes www.microsoft.com from REALITY presets but accepts it as a custom target', async () => {
    vi.spyOn(HttpUtil, 'post').mockResolvedValue({
      success: true,
      msg: '',
      obj: [
        {
          target: 'www.microsoft.com:443',
          host: 'www.microsoft.com',
          ip: '23.45.67.89',
          port: 443,
          feasible: true,
          tls13: true,
          tlsVersion: '1.3',
          h2: true,
          alpn: 'h2',
          x25519: true,
          curveID: 'X25519',
          certValid: true,
          certSubject: 'www.microsoft.com',
          certIssuer: 'DigiCert',
          notAfter: '2027-01-01T00:00:00Z',
          serverNames: ['www.microsoft.com', 'microsoft.com'],
          latencyMs: 14,
          reason: '',
        },
      ],
    });

    const onSelect = vi.fn();
    renderWithProviders(
      <NodeRealityTab node={mockNode} onUseTargetForInbound={onSelect} />,
    );

    const targets = screen.getByLabelText(/候选域名或 CIDR/) as HTMLTextAreaElement;
    expect(targets.value).toContain('www.cloudflare.com:443');
    expect(targets.value).not.toContain('www.microsoft.com');
    fireEvent.change(targets, { target: { value: 'www.microsoft.com:443' } });
    fireEvent.click(screen.getByRole('button', { name: /从本节点开始扫描/ }));
    expect(HttpUtil.post).toHaveBeenCalledWith(
      '/panel/api/nodes/scanReality/12',
      expect.objectContaining({ targets: 'www.microsoft.com:443' }),
      expect.anything(),
    );

    await waitFor(() => {
      expect(screen.getByText('14 ms')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: /一键以此新建入站/ }));
    expect(onSelect).toHaveBeenCalledWith({
      target: 'www.microsoft.com:443',
      serverNames: ['www.microsoft.com', 'microsoft.com'],
    });
  });

  it('displays tailed logs and Xray versions on Agent/Logs tab', async () => {
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url.includes('/xrayVersions')) {
        return { success: true, msg: '', obj: ['v26.6.27', 'v26.5.0'] };
      }
      return {
        success: true,
        msg: '',
        obj: {
          lines: ['2026/12/03 12:00:00 from 198.51.100.2:55111 accepted tcp:chatgpt.com:443 [n12-vless -> socks-ai]'],
          offline: false,
        },
      };
    });

    renderWithProviders(
      <NodeAgentLogsTab
        node={mockNode}
        onOpenInstallModal={() => {}}
        onRotateToken={() => {}}
        onRestartXray={async () => {}}
        restartingXray={false}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText(/chatgpt\.com:443/)).toBeTruthy();
    });
  });
});
