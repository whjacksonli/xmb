import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { EXAMPLES } from '@/generated/examples';
import type { Forward, Node } from '@/generated/zod';
import { HttpUtil } from '@/utils';
import { ForwardFormDrawer } from '@/features/forwards/ForwardFormDrawer';
import { NodeInboundDrawer } from '@/features/nodes/NodeInboundDrawer';
import {
  buildInboundWirePayload,
  EMPTY_LIMIT_FALLBACK,
} from '@/features/nodes/inboundDrawerForm';
import {
  createDefaultHttpUpgradeDraft,
  createDefaultHysteriaDraft,
  createDefaultXhttpDraft,
} from '@/features/nodes/inboundTransportDraft';

describe('2.1.2-2 / 2.1.2-3 / 2.1.2-4: XHTTP split-stream forward & inbound, flow cleanup, and REALITY target SNI', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  const validPubKey = 'AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE';
  const customDownKey = 'AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI';

  it('2.1.2-2: ForwardFormDrawer auto-fills XHTTP downloadSettings from target landing inbound and submits custom uplink/downlink overrides', async () => {
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/inbounds/get/88') {
        return {
          success: true,
          msg: '',
          obj: {
            id: 88,
            port: 443,
            streamSettings: JSON.stringify({
              network: 'xhttp',
              security: 'reality',
              xhttpSettings: {
                path: '/landing-xhttp',
                mode: 'stream-up',
                xPaddingBytes: '100-1000',
              },
              realitySettings: {
                serverNames: ['www.amazon.com'],
                shortIds: ['1a2b'],
                settings: {
                  publicKey: validPubKey,
                  fingerprint: 'chrome',
                  spiderX: '/',
                },
              },
            }),
          },
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    const postSpy = vi.spyOn(HttpUtil, 'post').mockResolvedValue({
      success: true,
      msg: 'ok',
      obj: {
        ...(EXAMPLES.Forward as Forward),
        id: 501,
        relayNodeId: 2,
        listenPort: 32001,
      },
    });

    const nodes: Node[] = [
      {
        ...(EXAMPLES.Node as Node),
        id: 2,
        name: 'HK-Relay',
        mode: 'agent',
        publicHost: 'relay-hk.example.com',
      },
      {
        ...(EXAMPLES.Node as Node),
        id: 3,
        name: 'JP-Landing',
        mode: 'agent',
        publicHost: 'direct-jp.example.com',
      },
    ];

    renderWithProviders(
      <ForwardFormDrawer
        open={true}
        onOpenChange={() => {}}
        presetRelayNodeId={2}
        presetTargetInboundId={88}
        nodes={nodes}
        inbounds={[
          {
            id: 88,
            remark: 'JP-XHTTP-Reality',
            protocol: 'vless',
            network: 'xhttp',
            security: 'reality',
            port: 443,
            nodeId: 3,
            nodeAddress: 'direct-jp.example.com',
          },
        ]}
        forwards={[]}
      />,
    );

    fireEvent.click(screen.getByRole('switch', { name: '启用转发 XHTTP 上下行分离' }));

    await waitFor(() => {
      expect((screen.getByLabelText('转发 XHTTP 下行地址') as HTMLInputElement).value).toBe(
        'direct-jp.example.com',
      );
    });
    expect((screen.getByLabelText('转发 XHTTP 下行 REALITY 公钥') as HTMLInputElement).value).toBe(
      validPubKey,
    );
    expect((screen.getByLabelText('转发 XHTTP 下行 REALITY SNI') as HTMLInputElement).value).toBe(
      'www.amazon.com',
    );
    expect((screen.getByLabelText('转发 XHTTP 下行 Path') as HTMLInputElement).value).toBe(
      '/landing-xhttp',
    );

    fireEvent.change(screen.getByLabelText('转发 XHTTP 下行 REALITY 公钥'), {
      target: { value: customDownKey },
    });
    fireEvent.click(
      screen.getByRole('button', { name: /自定义上行地址 \/ Path \/ REALITY \/ TLS 参数/ }),
    );
    fireEvent.change(screen.getByLabelText('转发 XHTTP 上行 Path'), {
      target: { value: '/relay-up' },
    });
    fireEvent.change(screen.getByLabelText('转发 XHTTP 上行 REALITY SNI'), {
      target: { value: 'up.amazon.com' },
    });

    fireEvent.click(screen.getByRole('button', { name: '创建并热更新' }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledTimes(1);
    });
    expect(postSpy.mock.calls[0]?.[0]).toBe('/panel/api/forwards/add');
    expect(postSpy.mock.calls[0]?.[1]).toMatchObject({
      relayNodeId: 2,
      targetInboundId: 88,
      xhttpSubConfig: {
        enabled: true,
        uplinkMode: 'stream-up',
        uplinkPath: '/relay-up',
        uplinkSni: 'up.amazon.com',
        downlinkAddress: 'direct-jp.example.com',
        downlinkPort: 443,
        downlinkPath: '/landing-xhttp',
        downlinkXPaddingBytes: '100-1000',
        downlinkSecurity: 'reality',
        downlinkSni: 'www.amazon.com',
        downlinkPublicKey: customDownKey,
        downlinkShortId: '1a2b',
        downlinkFingerprint: 'chrome',
      },
    });
  });

  it('2.1.2-3 & 2.1.2-4: buildInboundWirePayload clears residual client Vision flow on XHTTP switch and ensures REALITY target host is in serverNames', () => {
    const built = buildInboundWirePayload({
      isEdit: true,
      editingRow: {
        id: 77,
        protocol: 'vless',
        port: 443,
        listen: '',
        remark: 'TCP-to-XHTTP',
        enable: true,
        nodeId: 2,
        settings: JSON.stringify({
          decryption: 'none',
          encryption: 'none',
          clients: [
            {
              id: '11111111-2222-4333-8444-555555555555',
              email: 'u1@x',
              flow: 'xtls-rprx-vision',
              enable: true,
            },
          ],
        }),
        streamSettings: JSON.stringify({
          network: 'tcp',
          security: 'reality',
        }),
      },
      nodeId: 2,
      isLocalNode: false,
      remark: 'TCP-to-XHTTP',
      enable: true,
      protocol: 'vless',
      listen: '',
      port: '443',
      network: 'xhttp',
      security: 'reality',
      vlessDecryption: 'none',
      vlessEncryption: 'none',
      hasVlessDecryption: false,
      canHostFallbacks: false,
      fallbacks: [],
      hadStoredFallbacks: false,
      wsPath: '/',
      wsHost: '',
      grpcServiceName: 'grpc',
      httpUpgradeDraft: createDefaultHttpUpgradeDraft('/'),
      xhttpDraft: {
        ...createDefaultXhttpDraft('/xhttp'),
        mode: 'stream-up',
      },
      hysteriaDraft: createDefaultHysteriaDraft(),
      realityTarget: 'www.amazon.com:443',
      realityServerNames: 'amazon.com,amzn.com,buybox.amazon.com',
      realityPrivateKey: validPubKey,
      realityPublicKey: validPubKey,
      realityShortIds: 'a1b2',
      realityFingerprint: 'chrome',
      limitFallbackUpload: { ...EMPTY_LIMIT_FALLBACK },
      limitFallbackDownload: { ...EMPTY_LIMIT_FALLBACK },
      tlsServerName: '',
      tlsCertFile: '',
      tlsKeyFile: '',
      tlsFingerprint: 'chrome',
      tlsCertPin: '',
      tlsVerifyCertByName: '',
      ssMethod: '2022-blake3-aes-256-gcm',
      ssPassword: '',
      sniffingEnabled: false,
      shareAddrStrategy: 'node',
      shareAddr: '',
      forceDirectSub: false,
    });

    expect(built.ok).toBe(true);
    if (!built.ok) return;

    const savedSettings = JSON.parse(built.wire.settings) as {
      clients: Array<{ email: string; flow?: string }>;
    };
    expect(savedSettings.clients[0]?.flow ?? '').toBe('');

    const savedStream = JSON.parse(built.wire.streamSettings) as {
      realitySettings: {
        target: string;
        serverNames: string[];
      };
    };
    expect(savedStream.realitySettings.target).toBe('www.amazon.com:443');
    expect(savedStream.realitySettings.serverNames).toEqual([
      'www.amazon.com',
      'amazon.com',
      'amzn.com',
      'buybox.amazon.com',
    ]);
  });

  it('2.1.2-2: NodeInboundDrawer one-click fills current inbound direct downloadSettings with publicKey and xPaddingBytes', async () => {
    vi.spyOn(HttpUtil, 'get').mockResolvedValue({
      success: true,
      msg: '',
      obj: { privateKey: validPubKey, publicKey: validPubKey },
    });
    const postSpy = vi.spyOn(HttpUtil, 'post').mockResolvedValue({
      success: true,
      msg: 'ok',
      obj: { id: 109 },
    });

    renderWithProviders(
      <NodeInboundDrawer
        open={true}
        onOpenChange={() => {}}
        nodeId={3}
        isLocalNode={false}
        nodeAddress="direct-jp.example.com"
        editingRow={null}
        onSaved={() => {}}
      />,
    );

    fireEvent.click(screen.getByRole('button', { name: '3. 安全与 REALITY' }));
    fireEvent.click(screen.getByRole('button', { name: '一键生成密钥对' }));
    await waitFor(() => {
      expect(HttpUtil.get).toHaveBeenCalledWith(
        '/panel/api/server/getNewX25519Cert',
        undefined,
        expect.anything(),
      );
    });

    fireEvent.click(screen.getByRole('button', { name: '2. 传输配置' }));
    const netSelect = screen.getAllByRole('combobox')[0] as HTMLSelectElement;
    fireEvent.change(netSelect, { target: { value: 'xhttp' } });
    fireEvent.change(screen.getByLabelText('XHTTP Path'), { target: { value: '/self-dl' } });
    fireEvent.change(screen.getByLabelText('XHTTP 传输模式'), { target: { value: 'stream-up' } });

    fireEvent.click(screen.getByRole('switch', { name: '启用 XHTTP 独立下载通道' }));
    fireEvent.click(screen.getByRole('button', { name: '一键带入本入站直连参数' }));

    expect((screen.getByLabelText('XHTTP 下载通道地址') as HTMLInputElement).value).toBe(
      'direct-jp.example.com',
    );
    expect((screen.getByLabelText('XHTTP 下载通道 Path') as HTMLInputElement).value).toBe(
      '/self-dl',
    );

    fireEvent.click(screen.getByRole('button', { name: '创建入站' }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledTimes(1);
    });
    const wire = postSpy.mock.calls[0]?.[1] as { streamSettings: string };
    const parsed = JSON.parse(wire.streamSettings) as {
      xhttpSettings: {
        downloadSettings: {
          address: string;
          xhttpSettings: { path: string; xPaddingBytes: string };
          realitySettings: { publicKey: string; password: string };
        };
      };
    };
    expect(parsed.xhttpSettings.downloadSettings.address).toBe('direct-jp.example.com');
    expect(parsed.xhttpSettings.downloadSettings.xhttpSettings.path).toBe('/self-dl');
    expect(parsed.xhttpSettings.downloadSettings.xhttpSettings.xPaddingBytes).toBe('100-1000');
    expect(parsed.xhttpSettings.downloadSettings.realitySettings.publicKey).toBe(validPubKey);
  });
});
