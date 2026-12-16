import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { ThemeProvider } from '@/app/theme';
import {
  getPanelBasePath,
  getPanelBasePathPrefix,
  getPanelDbType,
  getPanelVersion,
} from '@/lib/runtime-globals';
import { IntlUtil } from '@/utils';

function clearRuntimeGlobals(): void {
  delete window.XMB_BASE_PATH;
  delete window.XMB_CUR_VER;
  delete window.XMB_DB_TYPE;
  delete window.X_UI_BASE_PATH;
  delete window.X_UI_CUR_VER;
  delete window.X_UI_DB_TYPE;
  document.head.innerHTML = '';
}

describe('runtime globals & non-root base path compatibility', () => {
  beforeEach(() => {
    vi.resetModules();
    clearRuntimeGlobals();
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    clearRuntimeGlobals();
  });

  it('prefers XMB_* globals over legacy X_UI_* and meta fallback', () => {
    document.head.innerHTML = '<meta name="base-path" content="/from-meta/">';
    expect(getPanelBasePath()).toBe('/from-meta/');
    expect(getPanelBasePathPrefix()).toBe('/from-meta');

    window.X_UI_BASE_PATH = '/legacy-path/';
    window.X_UI_CUR_VER = '2.0.10';
    window.X_UI_DB_TYPE = 'sqlite';
    expect(getPanelBasePath()).toBe('/legacy-path/');
    expect(getPanelBasePathPrefix()).toBe('/legacy-path');
    expect(getPanelVersion()).toBe('2.0.10');
    expect(getPanelDbType()).toBe('sqlite');

    window.XMB_BASE_PATH = '/xmb-path/';
    window.XMB_CUR_VER = '2.1.0';
    window.XMB_DB_TYPE = 'postgres';
    expect(getPanelBasePath()).toBe('/xmb-path/');
    expect(getPanelBasePathPrefix()).toBe('/xmb-path');
    expect(getPanelVersion()).toBe('2.1.0');
    expect(getPanelDbType()).toBe('postgres');
  });

  it('resolves WebSocket endpoint for root, XMB_BASE_PATH, and legacy X_UI_BASE_PATH', async () => {
    const openedUrls: string[] = [];
    class MockWebSocket {
      static OPEN = 1;
      static CONNECTING = 0;
      readyState = 0;
      constructor(url: string) {
        openedUrls.push(url);
      }
      addEventListener(): void {}
      close(): void {}
    }
    vi.stubGlobal('WebSocket', MockWebSocket);
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: {
        protocol: 'https:',
        host: 'panel.example.com',
        href: 'https://panel.example.com/',
        origin: 'https://panel.example.com',
        pathname: '/',
        replace: vi.fn(),
      },
    });

    window.XMB_BASE_PATH = '/xmb-sub/';
    window.X_UI_BASE_PATH = '/ignored-legacy/';
    const wsMod1 = await import('@/api/websocket');
    const c1 = wsMod1.getSharedWebSocketClient();
    c1.connect();
    c1.disconnect();

    vi.resetModules();
    clearRuntimeGlobals();
    window.X_UI_BASE_PATH = '/legacy-sub/';
    const wsMod2 = await import('@/api/websocket');
    const c2 = wsMod2.getSharedWebSocketClient();
    c2.connect();
    c2.disconnect();

    vi.resetModules();
    clearRuntimeGlobals();
    const wsMod3 = await import('@/api/websocket');
    const c3 = wsMod3.getSharedWebSocketClient();
    c3.connect();
    c3.disconnect();

    expect(openedUrls).toEqual([
      'wss://panel.example.com/xmb-sub/ws',
      'wss://panel.example.com/legacy-sub/ws',
      'wss://panel.example.com/ws',
    ]);
  });

  it('redirects LoginPage to non-root /panel/ using XMB_BASE_PATH and legacy fallback', async () => {
    for (const tc of [
      { xmb: '/xmb-sub/', legacy: '/ignored/', wantHref: '/xmb-sub/panel/', wantFetch: '/xmb-sub/login' },
      { xmb: undefined, legacy: '/legacy-sub/', wantHref: '/legacy-sub/panel/', wantFetch: '/legacy-sub/login' },
    ]) {
      cleanup();
      vi.resetModules();
      clearRuntimeGlobals();

      if (tc.xmb) window.XMB_BASE_PATH = tc.xmb;
      if (tc.legacy) window.X_UI_BASE_PATH = tc.legacy;
      document.head.innerHTML = '<meta name="csrf-token" content="tok">';

      const loc = {
        href: 'http://localhost/',
        origin: 'http://localhost',
        pathname: '/',
        protocol: 'http:',
        host: 'localhost',
        replace: vi.fn(),
      };
      Object.defineProperty(window, 'location', { configurable: true, value: loc });

      const fetchMock = vi.fn().mockImplementation((url: string) => {
        if (url.endsWith('/getTwoFactorEnable')) {
          return Promise.resolve(
            new Response(JSON.stringify({ success: true, msg: '', obj: false }), {
              status: 200,
              headers: { 'content-type': 'application/json' },
            }),
          );
        }
        return Promise.resolve(
          new Response(JSON.stringify({ success: true, msg: 'ok', obj: null }), {
            status: 200,
            headers: { 'content-type': 'application/json' },
          }),
        );
      });
      vi.stubGlobal('fetch', fetchMock);

      const httpMod = await import('@/api/http-init');
      httpMod.setupHttp();
      const { default: LoginPage } = await import('@/features/auth/LoginPage');

      render(
        <ThemeProvider>
          <LoginPage />
        </ThemeProvider>,
      );

      await waitFor(() => {
        expect(screen.getByPlaceholderText('请输入管理员用户名')).toBeTruthy();
      });

      fireEvent.change(screen.getByPlaceholderText('请输入管理员用户名'), {
        target: { value: 'admin' },
      });
      fireEvent.change(screen.getByPlaceholderText('请输入密码'), {
        target: { value: 'secret123' },
      });
      fireEvent.click(screen.getByRole('button', { name: '登录面板' }));

      await waitFor(() => {
        expect(loc.href).toBe(tc.wantHref);
      });
      const loginCall = fetchMock.mock.calls.find(
        (call) => typeof call[0] === 'string' && call[0].endsWith('/login'),
      );
      expect(loginCall?.[0]).toBe(tc.wantFetch);
    }
  });

  it('formats dates with zh-CN in IntlUtil without reloading or mutating cookies', () => {
    const reloadSpy = vi.fn();
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { reload: reloadSpy, href: 'http://localhost/', origin: 'http://localhost', pathname: '/' },
    });
    const formatted = IntlUtil.formatDate(Date.UTC(2026, 0, 15, 8, 30, 0));
    expect(formatted).toContain('2026');
    expect(reloadSpy).not.toHaveBeenCalled();
  });
});
