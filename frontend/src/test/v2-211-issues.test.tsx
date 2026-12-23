import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { queryClient } from '@/queryClient';
import { EXAMPLES } from '@/generated/examples';
import type { Node } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { getMessage } from '@/utils/messageBus';
import {
  isSameXrayVersion,
  NodeAgentLogsTab,
  normalizeXrayVersion,
} from '@/features/nodes/NodeAgentLogsTab';
import { NodeInboundDrawer } from '@/features/nodes/NodeInboundDrawer';
import { NodeOutboundDrawer, type RawOutboundRecord } from '@/features/nodes/NodeOutboundDrawer';
import { NodeRoutingTab } from '@/features/nodes/NodeRoutingTab';
import { normalizeSocksOutboundRecord } from '@/lib/xray/socks-outbound';

function makeNode(overrides: Partial<Node> = {}): Node {
  return {
    ...(EXAMPLES.Node as Node),
    id: 21,
    name: 'DMIT-US',
    mode: 'agent',
    status: 'online',
    enable: true,
    xrayVersion: '26.12.22',
    agentVersion: '2.1.1',
    appliedRev: 12,
    configRev: 12,
    ...overrides,
  };
}

describe('v2.1.1 test issues regression (2.1.1-1, 2.1.1-3, 2.1.1-4)', () => {
  beforeEach(() => {
    queryClient.clear();
    vi.restoreAllMocks();
  });

  describe('2.1.1-1: Xray version normalization and duplicate upgrade prevention', () => {
    it('normalizes leading v/V prefixes and rejects empty versions as equal', () => {
      expect(normalizeXrayVersion('v26.12.22')).toBe('26.12.22');
      expect(normalizeXrayVersion(' V26.12.22 ')).toBe('26.12.22');
      expect(isSameXrayVersion('26.12.22', 'v26.12.22')).toBe(true);
      expect(isSameXrayVersion('v26.12.22', '26.12.22')).toBe(true);
      expect(isSameXrayVersion('26.12.22', 'v26.10.31')).toBe(false);
      expect(isSameXrayVersion('', '')).toBe(false);
    });

    it.each([
      ['26.12.22', true],
      ['v26.10.31', false],
    ] as const)('blocks reinstalling %s but allows other versions', async (xrayVersion, latest) => {
      vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => ({
        success: true,
        msg: '',
        obj: url.includes('/xrayVersions') ? ['v26.12.22', 'v26.10.31'] : { lines: [], offline: false },
      }));
      const post = vi.spyOn(HttpUtil, 'post').mockResolvedValue({ success: true, msg: '', obj: null });
      renderWithProviders(
        <NodeAgentLogsTab
          node={makeNode({ xrayVersion })}
          onOpenInstallModal={() => {}}
          onRotateToken={() => {}}
          onRestartXray={async () => {}}
          restartingXray={false}
        />,
      );
      await screen.findByRole('option', { name: 'v26.12.22' });
      const select = screen.getByLabelText('目标版本');
      const button = screen.getByRole('button', { name: '切换 / 升级' }) as HTMLButtonElement;
      expect(Boolean(screen.queryByText('已是最新版本'))).toBe(latest);
      expect(button.disabled).toBe(latest);
      fireEvent.change(select, { target: { value: latest ? 'v26.12.22' : 'v26.10.31' } });
      expect(button.disabled).toBe(true);
      fireEvent.click(button);
      expect(post).not.toHaveBeenCalled();
      const version = latest ? 'v26.10.31' : 'v26.12.22';
      fireEvent.change(select, { target: { value: version } });
      fireEvent.click(button);
      await waitFor(() => expect(post).toHaveBeenCalledWith('/panel/api/nodes/installXray/21', { version }));
    });
  });

  describe('2.1.1-3: TLS file certificate ocspStapling defaults and legacy 3600 migration', () => {
    it('writes ocspStapling 0 for new TLS file certificates and preserves hot reload', async () => {
      vi.spyOn(HttpUtil, 'get').mockResolvedValue({ success: true, msg: '', obj: [] });
      const postSpy = vi.spyOn(HttpUtil, 'post').mockResolvedValue({
        success: true,
        msg: 'ok',
        obj: { id: 301 },
      });

      renderWithProviders(
        <NodeInboundDrawer
          open={true}
          onOpenChange={() => {}}
          nodeId={21}
          isLocalNode={false}
          editingRow={null}
          onSaved={() => {}}
        />,
      );

      fireEvent.click(screen.getByRole('button', { name: '3. 安全与 REALITY' }));
      fireEvent.click(screen.getByRole('button', { name: 'TLS' }));
      fireEvent.change(screen.getByLabelText('TLS SNI 域名'), {
        target: { value: 'tls.example.com' },
      });
      fireEvent.change(screen.getByLabelText('节点证书路径'), {
        target: { value: '/etc/ssl/fullchain.pem' },
      });
      fireEvent.change(screen.getByLabelText('节点私钥路径'), {
        target: { value: '/etc/ssl/privkey.pem' },
      });

      fireEvent.click(screen.getByRole('button', { name: '创建入站' }));

      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledTimes(1);
      });
      const sent = postSpy.mock.calls[0]?.[1] as { streamSettings: string };
      const parsedStream = JSON.parse(sent.streamSettings) as {
        tlsSettings: {
          certificates: Array<Record<string, unknown>>;
        };
      };
      expect(parsedStream.tlsSettings.certificates).toEqual([
        {
          certificateFile: '/etc/ssl/fullchain.pem',
          keyFile: '/etc/ssl/privkey.pem',
          ocspStapling: 0,
        },
      ]);
      expect(parsedStream.tlsSettings.certificates[0]?.oneTimeLoading).not.toBe(true);
    });

    it.each([[3600, 0], [7200, 7200]])('edits a file certificate with OCSP interval %i', async (old, expected) => {
      vi.spyOn(HttpUtil, 'get').mockResolvedValue({ success: true, msg: '', obj: [] });
      const post = vi.spyOn(HttpUtil, 'post').mockResolvedValue({ success: true, msg: '', obj: { id: 302 } });
      const file = {
        certificateFile: '/etc/ssl/legacy.cer', keyFile: '/etc/ssl/legacy.key',
        ocspStapling: old, oneTimeLoading: false, buildChain: true, usage: 'encipherment',
      };
      const other = { certificate: ['cert'], key: ['key'], ocspStapling: 7200 };
      const row = {
        id: 302, protocol: 'vless', port: 8443, remark: 'legacy-tls', enable: true, nodeId: 21,
        settings: JSON.stringify({ clients: [], decryption: 'none', encryption: 'none' }),
        streamSettings: JSON.stringify({
          network: 'tcp', security: 'tls',
          tlsSettings: { serverName: 'legacy.example.com', certificates: [file, other] },
        }),
      };
      renderWithProviders(
        <NodeInboundDrawer open onOpenChange={() => {}} nodeId={21} isLocalNode={false}
          editingRow={row} onSaved={() => {}} />,
      );
      fireEvent.click(screen.getByRole('button', { name: '保存入站' }));
      await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
      const sent = post.mock.calls[0][1] as { streamSettings: string };
      expect(JSON.parse(sent.streamSettings).tlsSettings.certificates).toEqual([
        { ...file, ocspStapling: expected }, other,
      ]);
    });
  });

  describe('2.1.1-4: SOCKS5 compatibility', () => {
    const endpoint = { address: '198.51.100.50', port: 1080 };
    const credentials = { user: 'alice', pass: ' test password ' };
    const server = { ...endpoint, users: [{ ...credentials, level: 2 }] };
    const legacy = {
      tag: 'socks-legacy', protocol: 'socks', sendThrough: '0.0.0.0',
      settings: { servers: [server], uot: true },
    };
    const flat = { ...legacy, settings: { ...endpoint, ...credentials, level: 2, uot: true } };
    const http = {
      tag: 'http-up', protocol: 'http',
      settings: { servers: [endpoint], headers: { 'X-Custom': 'keep' } },
    };
    const multiple = { ...legacy, settings: { servers: [server, endpoint] } };
    const multiUser = { ...legacy, settings: { servers: [{ ...server, users: [credentials, credentials] }] } };

    function openDrawer(editingOutbound: RawOutboundRecord | null) {
      const onSave = vi.fn();
      renderWithProviders(
        <NodeOutboundDrawer open onOpenChange={() => {}} editingOutbound={editingOutbound}
          existingTags={['direct', 'blocked']} onSave={onSave} />,
      );
      return onSave;
    }

    function change(label: string, value: string) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }

    function showRouting(outbounds: RawOutboundRecord[]) {
      const routing = {
        domainStrategy: 'AsIs',
        rules: [{ type: 'field', domain: ['geosite:openai'], outboundTag: legacy.tag }],
      };
      vi.spyOn(HttpUtil, 'get').mockResolvedValue({
        success: true, msg: '', obj: { nodeId: 21, outbounds, routing, dns: null },
      });
      const post = vi.spyOn(HttpUtil, 'post').mockResolvedValue({
        success: true, msg: '', obj: { ok: true, latencyMs: 32, synced: true },
      });
      renderWithProviders(<NodeRoutingTab nodeId={21} isLocalNode={false} onSynced={() => {}} />);
      return { post, routing };
    }

    it('preserves extra fields, rejects conflicting formats and never includes credentials in errors', () => {
      expect(normalizeSocksOutboundRecord(legacy)).toEqual({ ok: true, outbound: flat });
      expect(normalizeSocksOutboundRecord(http)).toEqual({ ok: true, outbound: http });
      const conflict = { ...legacy, settings: { ...legacy.settings, port: 8080 } };
      for (const record of [multiple, multiUser, conflict]) {
        const result = normalizeSocksOutboundRecord(record);
        expect(result.ok).toBe(false);
        if (!result.ok) {
          expect(result.error).toContain(legacy.tag);
          expect(result.error).not.toContain(credentials.pass.trim());
          expect(result.outbound).toEqual(record);
        }
      }
    });

    it.each([false, true])('creates a flat SOCKS5 outbound with auth=%s', (auth) => {
      const save = openDrawer(null);
      change('出站标识 Tag *', 'new');
      change('服务器地址 *', endpoint.address);
      if (auth) {
        change('认证用户名（可选）', credentials.user);
        change('认证密码（可选）', credentials.pass);
      }
      fireEvent.click(screen.getByRole('button', { name: '添加出站' }));
      expect(save).toHaveBeenCalledWith({
        tag: 'new', protocol: 'socks', settings: { ...endpoint, ...(auth ? credentials : {}) },
      }, null);
    });

    it('keeps HTTP settings nested', () => {
      const save = openDrawer(http);
      change('端口 *', '8888');
      fireEvent.click(screen.getByRole('button', { name: '更新出站' }));
      expect(save).toHaveBeenCalledWith({
        ...http, settings: { ...http.settings, servers: [{ ...endpoint, port: 8888 }] },
      }, http.tag);
    });

    it.each([legacy, flat])('prefills and edits SOCKS5 settings without losing fields %#', (record) => {
      const save = openDrawer(record);
      expect(screen.getByDisplayValue(endpoint.address)).toBeTruthy();
      expect((screen.getByLabelText('认证密码（可选）') as HTMLInputElement).value).toBe(credentials.pass);
      expect(screen.getByDisplayValue(credentials.user)).toBeTruthy();
      change('端口 *', '1081');
      fireEvent.click(screen.getByRole('button', { name: '更新出站' }));
      expect(save).toHaveBeenCalledWith({ ...flat, settings: { ...flat.settings, port: 1081 } }, legacy.tag);
    });

    it('preserves all accounts in JSON mode and blocks switching to a single-account form', () => {
      const error = vi.spyOn(getMessage(), 'error');
      const save = openDrawer(multiUser);
      expect(screen.getByRole('alert').textContent).toContain('2 个旧版 SOCKS5 认证账号');
      fireEvent.click(screen.getByRole('button', { name: '表单模式' }));
      expect(error).toHaveBeenCalledWith(expect.stringContaining(legacy.tag));
      expect(screen.queryByLabelText('服务器地址 *')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: '更新出站' }));
      expect(save).toHaveBeenCalledWith(multiUser, legacy.tag);
    });

    it('uses the same settings for probing, preflight and save, preserving routing', async () => {
      const { post, routing } = showRouting([legacy, http]);
      await screen.findAllByText(legacy.tag);
      expect(screen.getAllByText('198.51.100.50:1080')).toHaveLength(2);
      fireEvent.click(screen.getAllByRole('button', { name: '从本节点测试' })[0]);
      expect(post).toHaveBeenCalledWith('/panel/api/nodes/testOutbound/21',
        expect.objectContaining({ outbound: flat, allOutbounds: [flat, http] }), expect.anything());
      const payload = expect.objectContaining({ outbounds: [flat, http], routing });
      fireEvent.click(screen.getByRole('button', { name: 'Xray 预检 (-test)' }));
      expect(post).toHaveBeenCalledWith('/panel/api/nodes/testConfig/21', payload, expect.anything());
      fireEvent.click(screen.getByRole('button', { name: '保存并下发节点' }));
      await waitFor(() => expect(post).toHaveBeenCalledWith('/panel/api/nodes/xraySettings/21', payload));
    });

    it('blocks probing and saving multiple servers', async () => {
      const { post } = showRouting([multiple]);
      await screen.findByText('需检查配置');
      expect(screen.getByText(/198\.51\.100\.50:1080 等 2 个服务器/)).toBeTruthy();
      for (const name of ['从本节点测试', 'Xray 预检 (-test)', '保存并下发节点']) {
        fireEvent.click(screen.getByRole('button', { name }));
      }
      expect(post).not.toHaveBeenCalled();
    });
  });
});
