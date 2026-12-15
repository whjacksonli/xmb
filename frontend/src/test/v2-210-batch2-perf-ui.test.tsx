import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { queryClient } from '@/queryClient';
import { renderWithProviders } from './test-utils';
import { HttpUtil } from '@/utils';
import { EXAMPLES } from '@/generated/examples';
import type { Forward, Node } from '@/generated/zod';
import UsersPage from '@/features/users/UsersPage';
import NodeDetailPage from '@/features/nodes/NodeDetailPage';
import NodesPage from '@/features/nodes/NodesPage';
import { CommandPalette } from '@/app/CommandPalette';

describe('Batch 2 UI performance and consistency fixes', () => {
  beforeEach(() => {
    queryClient.clear();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('uses filtered count for totalPages, sends deactive filter, and unifies row online badge with summary.online', async () => {
    const pagedQueries: string[] = [];
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url.startsWith('/panel/api/clients/list/paged')) {
        pagedQueries.push(url);
        const isDeactive = url.includes('filter=deactive');
        return {
          success: true,
          msg: '',
          obj: {
            items: [
              {
                email: 'online-user@example.com',
                subId: 'subon1',
                enable: true,
                totalGB: 0,
                expiryTime: 0,
                limitIp: 0,
                reset: 0,
                inboundIds: [1],
              },
              {
                email: 'disabled-user@example.com',
                subId: 'suboff1',
                enable: false,
                totalGB: 0,
                expiryTime: 0,
                limitIp: 0,
                reset: 0,
                inboundIds: [],
              },
            ].filter((item) => (!isDeactive ? true : !item.enable)),
            total: 100,
            filtered: isDeactive ? 3 : 100,
            page: 1,
            pageSize: 25,
            summary: {
              total: 100,
              active: 97,
              online: ['online-user@example.com'],
              depleted: [],
              expiring: [],
              deactive: ['disabled-user@example.com'],
            },
          },
        };
      }
      if (url.startsWith('/panel/api/inbounds/options')) {
        return { success: true, msg: '', obj: [] };
      }
      return { success: true, msg: '', obj: [] };
    });

    vi.spyOn(HttpUtil, 'post').mockImplementation(async () => ({
      success: true,
      msg: '',
      obj: [],
    }));

    renderWithProviders(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );

    await screen.findByText('online-user@example.com');
    expect(screen.getAllByText('在线').length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText('第 1 / 4 页')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '已停用' }));

    await waitFor(() => {
      expect(pagedQueries.some((u) => u.includes('filter=deactive'))).toBe(true);
    });
    await waitFor(() => {
      expect(screen.queryByText('第 1 / 4 页')).toBeNull();
    });
    expect(screen.getByText('disabled-user@example.com')).toBeTruthy();
  });

  it('passes omitSummary=true in CommandPalette client search', async () => {
    let capturedParams: unknown = null;
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string, params?: unknown) => {
      if (url === '/panel/api/clients/list/paged') {
        capturedParams = params;
        return {
          success: true,
          msg: '',
          obj: {
            items: [],
            total: 0,
            filtered: 0,
            page: 1,
            pageSize: 8,
            summary: {
              total: 0,
              active: 0,
              online: [],
              depleted: [],
              expiring: [],
              deactive: [],
            },
          },
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    renderWithProviders(
      <MemoryRouter>
        <CommandPalette open={true} onOpenChange={() => {}} />
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(capturedParams).toMatchObject({
        page: 1,
        pageSize: 8,
        omitSummary: true,
      });
    });
  });

  it('fetches node-scoped inbound summaries on NodeDetailPage and loads full inbound only on edit', async () => {
    const node: Node = {
      ...(EXAMPLES.Node as Node),
      id: 21,
      name: 'JP-Tokyo-21',
      mode: 'agent',
      status: 'online',
      enable: true,
    };

    const getUrls: string[] = [];
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      getUrls.push(url);
      if (url === '/panel/api/nodes/list') {
        return { success: true, msg: '', obj: [node] };
      }
      if (url === '/panel/api/forwards/list') {
        return { success: true, msg: '', obj: [] };
      }
      if (url === '/panel/api/inbounds/node/21') {
        return {
          success: true,
          msg: '',
          obj: [
            {
              id: 501,
              nodeId: 21,
              tag: 'n21-vless-443',
              remark: 'JP-XHTTP-Reality',
              protocol: 'vless',
              port: 443,
              network: 'xhttp',
              security: 'reality',
              enable: true,
              up: 1024,
              down: 2048,
              total: 0,
              expiryTime: 0,
              clientCount: 42,
            },
          ],
        };
      }
      if (url === '/panel/api/inbounds/get/501') {
        return {
          success: true,
          msg: '',
          obj: {
            id: 501,
            nodeId: 21,
            tag: 'n21-vless-443',
            remark: 'JP-XHTTP-Reality',
            protocol: 'vless',
            port: 443,
            enable: true,
            settings: JSON.stringify({ clients: [], decryption: 'none' }),
            streamSettings: JSON.stringify({ network: 'xhttp', security: 'reality' }),
            sniffing: JSON.stringify({ enabled: false, destOverride: ['http', 'tls'] }),
          },
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    renderWithProviders(
      <MemoryRouter initialEntries={['/nodes/21/inbounds']}>
        <Routes>
          <Route path="/nodes/:id/:tab" element={<NodeDetailPage />} />
        </Routes>
      </MemoryRouter>,
    );

    await screen.findByText('JP-XHTTP-Reality');
    expect(screen.getByText('42 个')).toBeTruthy();
    expect(getUrls).toContain('/panel/api/inbounds/node/21');
    expect(getUrls).not.toContain('/panel/api/inbounds/list');
    expect(getUrls).not.toContain('/panel/api/inbounds/get/501');

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '编辑' }));
    });

    await waitFor(() => {
      expect(getUrls).toContain('/panel/api/inbounds/get/501');
    });
  });

  it('requires two-step confirmation on NodesPage and sends cascade=true on final delete', async () => {
    const staleNode: Node = {
      ...(EXAMPLES.Node as Node),
      id: 33,
      name: 'HK-Retired-33',
      mode: 'agent',
      status: 'offline',
      enable: true,
      inboundCount: 1,
      forwardCount: 1,
    };

    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/nodes/list') {
        return { success: true, msg: '', obj: [staleNode] };
      }
      if (url === '/panel/api/inbounds/node/33') {
        return {
          success: true,
          msg: '',
          obj: [
            {
              id: 801,
              nodeId: 33,
              tag: 'hk-vless-443',
              remark: 'HK-VLESS',
              protocol: 'vless',
              port: 443,
              network: 'tcp',
              security: 'reality',
              enable: true,
              up: 0,
              down: 0,
              total: 0,
              expiryTime: 0,
              clientCount: 3,
            },
          ],
        };
      }
      if (url === '/panel/api/forwards/list') {
        return {
          success: true,
          msg: '',
          obj: [
            {
              ...(EXAMPLES.Forward as Forward),
              id: 901,
              relayNodeId: 10,
              landingNodeId: 33,
              terminalNodeId: 33,
              listenPort: 21001,
              remark: '沪港专线',
            },
          ],
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    const postCalls: Array<{ url: string; data: unknown }> = [];
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      postCalls.push({ url, data });
      return { success: true, msg: '已删除', obj: 33 };
    });

    renderWithProviders(
      <MemoryRouter>
        <NodesPage />
      </MemoryRouter>,
    );

    await screen.findByText('HK-Retired-33');
    fireEvent.click(screen.getByRole('button', { name: '删除节点' }));

    await screen.findByText('HK-VLESS:443');
    await screen.findByText('沪港专线 (:21001)');
    expect(postCalls).toHaveLength(0);

    fireEvent.click(screen.getByRole('button', { name: '下一步：确认级联删除' }));
    await screen.findByText(/即将彻底删除节点「HK-Retired-33」且不可恢复/);
    expect(postCalls).toHaveLength(0);

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '确认彻底删除' }));
    });

    expect(postCalls).toEqual([
      {
        url: '/panel/api/nodes/del/33',
        data: { cascade: true },
      },
    ]);
  });
});
