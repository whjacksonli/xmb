import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { renderWithProviders } from './test-utils';
import { HttpUtil } from '@/utils';
import UsersPage from '@/features/users/UsersPage';
import { UserFormDrawer, type UserSaveInput } from '@/features/users/UserFormDrawer';

describe('multi-transport VLESS flow policy and per-inbound overrides', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('defaults new user with mixed TCP + plain XHTTP + vlessenc XHTTP to TCP Vision and XHTTP no-flow', async () => {
    vi.spyOn(HttpUtil, 'get').mockResolvedValue({ success: true, msg: '', obj: [] });
    let captured: UserSaveInput | null = null;
    const onSave = vi.fn().mockImplementation(async (input: UserSaveInput) => {
      captured = input;
      return true;
    });

    renderWithProviders(
      <UserFormDrawer
        open={true}
        onOpenChange={() => {}}
        mode="add"
        client={null}
        hydrated={null}
        inbounds={[
          {
            id: 101,
            remark: 'KFC01-TCP',
            protocol: 'vless',
            network: 'tcp',
            security: 'reality',
            tlsFlowCapable: true,
            port: 443,
            nodeId: 1,
          },
          {
            id: 102,
            remark: 'Nov-XHTTP-Plain',
            protocol: 'vless',
            network: 'xhttp',
            security: 'reality',
            tlsFlowCapable: false,
            port: 14444,
            nodeId: 1,
          },
          {
            id: 103,
            remark: 'KSS-XHTTP-Enc',
            protocol: 'vless',
            network: 'xhttp',
            security: 'none',
            tlsFlowCapable: true,
            port: 24444,
            nodeId: 1,
          },
        ]}
        onSave={onSave}
      />,
    );

    const select = screen.getByLabelText('VLESS Flow 流控策略') as HTMLSelectElement;
    expect(select.value).toBe('auto_tcp');

    const tcpFlowBtn = screen.getByRole('button', { name: '切换 KFC01-TCP 流控' });
    const encXhttpFlowBtn = screen.getByRole('button', { name: '切换 KSS-XHTTP-Enc 流控' });
    expect(tcpFlowBtn.textContent).toBe('Vision');
    expect(encXhttpFlowBtn.textContent).toBe('无流控');

    fireEvent.click(screen.getByRole('button', { name: '创建用户' }));

    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(captured).not.toBeNull();
    expect(captured!.clientPayload.flow).toBe('xtls-rprx-vision');
    expect(captured!.inboundIds).toEqual([101, 102, 103]);
    expect(captured!.createInboundFlows).toEqual({ 103: '' });
  });

  it('recovers a user stuck on no-flow to auto_tcp and supports independent per-inbound toggling on edit', async () => {
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url.startsWith('/panel/api/clients/list/paged')) {
        return {
          success: true,
          msg: '',
          obj: {
            items: [
              {
                email: 'multiuser',
                subId: 'multisub12345678',
                enable: true,
                totalGB: 0,
                expiryTime: 0,
                limitIp: 0,
                reset: 0,
                comment: '',
                inboundIds: [11, 12, 13, 14],
              },
            ],
            total: 1,
            filtered: 1,
            page: 1,
            pageSize: 25,
            summary: {
              total: 1,
              active: 1,
              online: [],
              depleted: [],
              expiring: [],
              deactive: [],
            },
          },
        };
      }
      if (url.startsWith('/panel/api/clients/get?email=')) {
        return {
          success: true,
          msg: '',
          obj: {
            client: {
              email: 'multiuser',
              subId: 'multisub12345678',
              uuid: '3b548088-9639-4e01-ac13-681111111111',
              password: 'ss-pw',
              auth: 'hy2-auth',
              flow: '',
              totalGB: 0,
              expiryTime: 0,
              limitIp: 0,
              reset: 0,
              comment: '',
              enable: true,
            },
            inboundIds: [11, 12, 13, 14],
            inboundFlows: {
              '11': '',
              '12': '',
              '13': '',
              '14': '',
            },
            externalLinks: [],
          },
        };
      }
      if (url.startsWith('/panel/api/inbounds/options')) {
        return {
          success: true,
          msg: '',
          obj: [
            {
              id: 11,
              remark: 'TCP-Node-1',
              protocol: 'vless',
              network: 'tcp',
              security: 'reality',
              tlsFlowCapable: true,
              port: 443,
              nodeId: 1,
            },
            {
              id: 12,
              remark: 'TCP-Node-2',
              protocol: 'vless',
              network: 'tcp',
              security: 'reality',
              tlsFlowCapable: true,
              port: 8443,
              nodeId: 1,
            },
            {
              id: 13,
              remark: 'XHTTP-Plain-Node',
              protocol: 'vless',
              network: 'xhttp',
              security: 'reality',
              tlsFlowCapable: false,
              port: 14444,
              nodeId: 1,
            },
            {
              id: 14,
              remark: 'XHTTP-Enc-Node',
              protocol: 'vless',
              network: 'xhttp',
              security: 'none',
              tlsFlowCapable: true,
              port: 24444,
              nodeId: 1,
            },
          ],
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    const writeCalls: Array<{ url: string; data: unknown }> = [];
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      if (url === '/panel/api/clients/onlines') {
        return { success: true, msg: '', obj: [] };
      }
      if (url === '/panel/api/setting/defaultSettings') {
        return { success: true, msg: '', obj: {} };
      }
      writeCalls.push({ url, data });
      return { success: true, msg: '', obj: null };
    });

    renderWithProviders(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );

    fireEvent.click(await screen.findByTitle('编辑用户'));

    const select = (await screen.findByLabelText('VLESS Flow 流控策略')) as HTMLSelectElement;
    expect(select.value).toBe('none');

    fireEvent.change(select, { target: { value: 'auto_tcp' } });
    expect(screen.getByRole('button', { name: '切换 TCP-Node-1 流控' }).textContent).toBe('Vision');
    expect(screen.getByRole('button', { name: '切换 TCP-Node-2 流控' }).textContent).toBe('Vision');
    expect(screen.getByRole('button', { name: '切换 XHTTP-Enc-Node 流控' }).textContent).toBe(
      '无流控',
    );

    fireEvent.click(screen.getByRole('button', { name: '切换 TCP-Node-2 流控' }));
    expect(screen.getByRole('button', { name: '切换 TCP-Node-2 流控' }).textContent).toBe('无流控');
    expect(select.value).toBe('custom');

    fireEvent.click(screen.getByRole('button', { name: '保存用户' }));

    await waitFor(() => {
      expect(writeCalls).toHaveLength(1);
    });
    expect(writeCalls[0]).toEqual({
      url: '/panel/api/clients/update?email=multiuser',
      data: {
        flow: 'xtls-rprx-vision',
        inboundFlows: {
          12: '',
          14: '',
        },
      },
    });
  });
});
