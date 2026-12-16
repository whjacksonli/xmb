import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { HttpUtil } from '@/utils';
import {
  buildExternalProxyUriFromState,
  createDefaultExternalProxyState,
  parseExternalProxyUriToState,
} from '@/lib/xray/external-target-uri';
import { UserShareModal } from '@/features/users/UserShareModal';
import { loadClientShareLinks } from '@/lib/clients/share-links';
import { NodeFormDrawer } from '@/features/nodes/NodeFormDrawer';
import { EXAMPLES } from '@/generated/examples';
import type { Node } from '@/generated/zod';

describe('external front machine, external target URI helper, and subscription preview reorder', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('round-trips Shadowsocks and VLESS REALITY form state to share URIs', () => {
    const ssBuilt = buildExternalProxyUriFromState(
      {
        ...createDefaultExternalProxyState(),
        mode: 'shadowsocks',
        ssMethod: '2022-blake3-aes-128-gcm',
        ssPassword: 'mySecretKey123',
      },
      '198.51.100.22',
      8388,
      'SG-SS',
    );
    expect(ssBuilt.error).toBeUndefined();
    expect(ssBuilt.uri).toContain('@198.51.100.22:8388#SG-SS');

    const ssParsed = parseExternalProxyUriToState(ssBuilt.uri);
    expect(ssParsed).not.toBeNull();
    expect(ssParsed?.host).toBe('198.51.100.22');
    expect(ssParsed?.port).toBe(8388);
    expect(ssParsed?.state.mode).toBe('shadowsocks');
    expect(ssParsed?.state.ssPassword).toBe('mySecretKey123');

    const vlessBuilt = buildExternalProxyUriFromState(
      {
        ...createDefaultExternalProxyState(),
        mode: 'vless',
        vlessUuid: '11111111-2222-3333-4444-555555555555',
        vlessFlow: 'xtls-rprx-vision',
        network: 'tcp',
        security: 'reality',
        sni: 'www.microsoft.com',
        realityPublicKey: 'PubKeyAbc123',
        realityShortId: '01ab',
      },
      'jp.example.com',
      443,
      'JP-REALITY',
    );
    expect(vlessBuilt.error).toBeUndefined();
    const vlessParsed = parseExternalProxyUriToState(vlessBuilt.uri);
    expect(vlessParsed?.state.mode).toBe('vless');
    expect(vlessParsed?.state.vlessUuid).toBe('11111111-2222-3333-4444-555555555555');
    expect(vlessParsed?.state.realityPublicKey).toBe('PubKeyAbc123');
    expect(vlessParsed?.state.sni).toBe('www.microsoft.com');
  });

  it('creates an external front machine with mode=external and required publicHost', async () => {
    let submittedPayload: unknown = null;
    const createdNode: Node = {
      ...(EXAMPLES.Node as Node),
      id: 88,
      name: '深圳移动前置',
      mode: 'external',
      status: 'manual',
      publicHost: 'sz-front.example.com',
      address: 'sz-front.example.com',
    };
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      if (url === '/panel/api/nodes/add') {
        submittedPayload = data;
        return {
          success: true,
          msg: '',
          obj: {
            node: createdNode,
            masterWsUrl: '',
            installCommand: '',
          },
        };
      }
      return { success: true, msg: '', obj: null };
    });

    const onSaved = vi.fn();
    renderWithProviders(
      <NodeFormDrawer
        open={true}
        onOpenChange={vi.fn()}
        mode="add"
        node={null}
        onSaved={onSaved}
      />,
    );

    fireEvent.click(screen.getByText('自定义前置机（仅登记 IP）'));
    fireEvent.change(screen.getByPlaceholderText('例如 深圳移动前置 / 广港专线入口'), {
      target: { value: '深圳移动前置' },
    });
    fireEvent.change(screen.getByPlaceholderText('必填，例如 120.24.x.x 或 cn-entry.example.com'), {
      target: { value: 'sz-front.example.com' },
    });
    fireEvent.click(screen.getByText('创建前置机'));

    await waitFor(() => {
      expect(submittedPayload).toMatchObject({
        name: '深圳移动前置',
        mode: 'external',
        publicHost: 'sz-front.example.com',
      });
      expect(onSaved).toHaveBeenCalled();
    });
  });

  it('loads subPreview items and saves reordered keys via subOrder endpoint', async () => {
    let savedPayload: unknown = null;
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/clients/alice/subPreview') {
        return {
          success: true,
          msg: '',
          obj: [
            {
              key: 'fwd:10',
              kind: 'forward',
              protocol: 'vless',
              remark: '深圳前置 → 香港跳板 → 东京落地',
              address: 'sz.example.com',
              port: 21001,
              link: 'vless://u@sz.example.com:21001#1',
              links: ['vless://u@sz.example.com:21001#1'],
            },
            {
              key: 'fwd:11',
              kind: 'external_forward',
              protocol: 'shadowsocks',
              remark: '专线入口 · 新加坡SS',
              address: 'sz.example.com',
              port: 21002,
              link: 'ss://cred@sz.example.com:21002#2',
              links: ['ss://cred@sz.example.com:21002#2'],
            },
          ],
        };
      }
      return { success: true, msg: '', obj: [] };
    });
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      if (url === '/panel/api/clients/alice/subOrder') {
        savedPayload = data;
      }
      return { success: true, msg: '订阅顺序已保存', obj: null };
    });

    renderWithProviders(
      <UserShareModal
        open={true}
        onOpenChange={vi.fn()}
        client={{ email: 'alice', subId: 'sub123456' }}
        inboundsById={{}}
        subPath="s"
        webDomain="panel.example.com"
      />,
    );

    await waitFor(() => {
      expect(screen.getByText('专线入口 · 新加坡SS')).toBeTruthy();
    });

    fireEvent.click(screen.getByLabelText('上移 专线入口 · 新加坡SS'));
    const saveBtn = await screen.findByText('保存顺序');
    fireEvent.click(saveBtn);

    await waitFor(() => {
      expect(savedPayload).toEqual({
        keys: ['fwd:11', 'fwd:10'],
        applyGlobal: true,
      });
    });
  });

  it('fails closed without leaking direct landing links when forwards list or subPreview fails', async () => {
    const getSpy = vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/forwards/list') {
        return { success: false, msg: 'db error', obj: null };
      }
      if (url === '/panel/api/clients/alice/subPreview') {
        return { success: false, msg: 'db error', obj: null };
      }
      if (url.startsWith('/panel/api/inbounds/get/')) {
        throw new Error('direct inbound must not be fetched when forwards or subPreview fails');
      }
      return { success: true, msg: '', obj: [] };
    });

    const links = await loadClientShareLinks(
      { id: 7, email: 'alice', inboundIds: [101] },
      { 101: { id: 101, nodeAddress: 'secret-landing.example.com', forceDirectSub: false } },
    );
    expect(links).toEqual([]);

    renderWithProviders(
      <UserShareModal
        open={true}
        onOpenChange={vi.fn()}
        client={{ id: 7, email: 'alice', subId: 'sub123456', inboundIds: [101] }}
        inboundsById={{
          101: { id: 101, nodeAddress: 'secret-landing.example.com', forceDirectSub: false },
        }}
        subPath="s"
        webDomain="panel.example.com"
      />,
    );

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        '/panel/api/clients/alice/subPreview',
        undefined,
        { silent: true },
      );
    });
    expect(screen.queryByText(/secret-landing\.example\.com/)).toBeNull();
  });
});
