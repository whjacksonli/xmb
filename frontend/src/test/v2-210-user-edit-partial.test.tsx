import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { renderWithProviders } from './test-utils';
import { HttpUtil } from '@/utils';
import UsersPage from '@/features/users/UsersPage';

function mockUsersPageGets(
  hydrateImpl: () => Promise<{ success: boolean; msg: string; obj: unknown }>,
) {
  return vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
    if (url.startsWith('/panel/api/clients/list/paged')) {
      return {
        success: true,
        msg: '',
        obj: {
          items: [
            {
              email: 'alice@example.com',
              subId: 'alicesub12345678',
              enable: true,
              totalGB: 1234567890,
              expiryTime: 1810045397456,
              limitIp: 2,
              reset: 30,
              comment: 'old-note',
              inboundIds: [10],
              traffic: {
                up: 100,
                down: 200,
                total: 1234567890,
                expiryTime: 1810045397456,
                enable: true,
              },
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
      return hydrateImpl();
    }
    if (url.startsWith('/panel/api/inbounds/options')) {
      return {
        success: true,
        msg: '',
        obj: [
          { id: 10, remark: 'HK-VLESS', protocol: 'vless', port: 443, tag: 'hk-443', nodeId: 1 },
          { id: 20, remark: 'JP-XHTTP', protocol: 'vless', port: 8443, tag: 'jp-8443', nodeId: 2 },
        ],
      };
    }
    if (url.startsWith('/panel/api/nodes/list')) {
      return { success: true, msg: '', obj: [] };
    }
    return { success: true, msg: '', obj: [] };
  });
}

describe('user edit partial update and hydration failure protection', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('blocks editing and issues zero write requests when detail hydration fails, then recovers on retry', async () => {
    let attempts = 0;
    mockUsersPageGets(async () => {
      attempts += 1;
      if (attempts === 1) {
        return { success: false, msg: 'temporary db error', obj: null };
      }
      return {
        success: true,
        msg: '',
        obj: {
          client: {
            email: 'alice@example.com',
            subId: 'alicesub12345678',
            uuid: '11111111-2222-3333-4444-555555555555',
            password: 'secret-ss-password',
            auth: 'distinct-hy2-auth',
            flow: 'xtls-rprx-vision',
            totalGB: 1234567890,
            expiryTime: 1810045397456,
            limitIp: 2,
            reset: 30,
            comment: 'old-note',
            enable: true,
          },
          inboundIds: [10],
          externalLinks: [
            {
              kind: 'link',
              value: 'vless://11111111-2222-3333-4444-555555555555@ext.example.com:443#Ext1',
              remark: 'Ext1',
            },
          ],
        },
      };
    });

    const postCalls: Array<{ url: string; data: unknown }> = [];
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      if (url === '/panel/api/clients/onlines') {
        return { success: true, msg: '', obj: [] };
      }
      if (url === '/panel/api/setting/defaultSettings') {
        return { success: true, msg: '', obj: {} };
      }
      postCalls.push({ url, data });
      return { success: true, msg: '', obj: null };
    });

    renderWithProviders(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );

    const editBtn = await screen.findByTitle('编辑用户');
    fireEvent.click(editBtn);

    await screen.findByText(/无法读取该用户的完整详情/);
    const saveBtn = screen.getByRole('button', { name: '保存用户' }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(true);
    fireEvent.click(saveBtn);
    expect(postCalls).toHaveLength(0);

    fireEvent.click(screen.getByRole('button', { name: '重试读取' }));
    const commentInput = (await screen.findByPlaceholderText('可选备注信息')) as HTMLInputElement;
    expect(commentInput.value).toBe('old-note');
    expect((screen.getByRole('button', { name: '保存用户' }) as HTMLButtonElement).disabled).toBe(
      false,
    );
  });

  it('sends only changed fields and skips externalLinks replace when editing comment only', async () => {
    mockUsersPageGets(async () => ({
      success: true,
      msg: '',
      obj: {
        client: {
          email: 'alice@example.com',
          subId: 'alicesub12345678',
          uuid: '11111111-2222-3333-4444-555555555555',
          password: 'secret-ss-password',
          auth: 'distinct-hy2-auth',
          flow: 'xtls-rprx-vision',
          totalGB: 1234567890,
          expiryTime: 1810045397456,
          limitIp: 2,
          reset: 30,
          comment: 'old-note',
          enable: true,
        },
        inboundIds: [10],
        externalLinks: [
          {
            kind: 'link',
            value: 'vless://11111111-2222-3333-4444-555555555555@ext.example.com:443#Ext1',
            remark: 'Ext1',
          },
        ],
      },
    }));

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
    const commentInput = await screen.findByPlaceholderText('可选备注信息');
    fireEvent.change(commentInput, { target: { value: 'updated-remark-only' } });
    fireEvent.click(screen.getByRole('button', { name: '保存用户' }));

    await waitFor(() => {
      expect(writeCalls).toHaveLength(1);
    });
    expect(writeCalls[0]).toEqual({
      url: '/panel/api/clients/update?email=alice%40example.com',
      data: { comment: 'updated-remark-only' },
    });
  });

  it('preserves unsaved inputs when externalLinks save fails and retries only remaining steps', async () => {
    mockUsersPageGets(async () => ({
      success: true,
      msg: '',
      obj: {
        client: {
          email: 'alice@example.com',
          subId: 'alicesub12345678',
          uuid: '11111111-2222-3333-4444-555555555555',
          password: 'secret-ss-password',
          auth: 'distinct-hy2-auth',
          flow: 'xtls-rprx-vision',
          totalGB: 1234567890,
          expiryTime: 1810045397456,
          limitIp: 2,
          reset: 30,
          comment: 'old-note',
          enable: true,
        },
        inboundIds: [10],
        externalLinks: [],
      },
    }));

    let extAttempt = 0;
    const writeCalls: Array<{ url: string; data: unknown }> = [];
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string, data?: unknown) => {
      if (url === '/panel/api/clients/onlines') {
        return { success: true, msg: '', obj: [] };
      }
      if (url === '/panel/api/setting/defaultSettings') {
        return { success: true, msg: '', obj: {} };
      }
      writeCalls.push({ url, data });
      if (url.endsWith('/externalLinks')) {
        extAttempt += 1;
        if (extAttempt === 1) {
          return { success: false, msg: 'save links failed', obj: null };
        }
      }
      return { success: true, msg: '', obj: null };
    });

    renderWithProviders(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );

    fireEvent.click(await screen.findByTitle('编辑用户'));
    const commentInput = await screen.findByPlaceholderText('可选备注信息');
    fireEvent.change(commentInput, { target: { value: 'note-step-1' } });
    fireEvent.click(screen.getByText('JP-XHTTP'));

    const extTextarea = screen.getByPlaceholderText(/粘贴一条或多行/);
    fireEvent.change(extTextarea, {
      target: { value: 'ss://YWVzLTI1Ni1nY206cGFzcw@198.51.100.9:8388#NewSS' },
    });

    fireEvent.click(screen.getByRole('button', { name: '保存用户' }));

    await waitFor(() => {
      expect(writeCalls.map((c) => c.url)).toEqual([
        '/panel/api/clients/update?email=alice%40example.com',
        '/panel/api/clients/alice%40example.com/attach',
        '/panel/api/clients/alice%40example.com/externalLinks',
      ]);
    });

    expect((screen.getByPlaceholderText(/粘贴一条或多行/) as HTMLTextAreaElement).value).toBe(
      'ss://YWVzLTI1Ni1nY206cGFzcw@198.51.100.9:8388#NewSS',
    );

    writeCalls.length = 0;
    fireEvent.click(screen.getByRole('button', { name: '保存用户' }));

    await waitFor(() => {
      expect(writeCalls).toEqual([
        {
          url: '/panel/api/clients/alice%40example.com/externalLinks',
          data: {
            externalLinks: [
              {
                kind: 'link',
                value: 'ss://YWVzLTI1Ni1nY206cGFzcw@198.51.100.9:8388#NewSS',
                remark: '',
              },
            ],
          },
        },
      ]);
    });
  });
});
