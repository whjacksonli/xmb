import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import type { ProxyOptions } from 'vite';
import { afterEach, describe, expect, it } from 'vitest';

import {
  createViteConfig,
  DEFAULT_BACKEND_URL,
  loadBackendTargets,
  resolveBackendTargets,
} from '../../vite.config.js';

const HTTP_RULE_MAIN = '^/(?:[^/]+/)?(login|logout|getTwoFactorEnable|csrf-token|panel|server)(?:/|$)';
const HTTP_RULE_ROOT = '^/$';
const HTTP_RULE_SUBROOT = '^/[^/]+/$';
const WS_RULE = '^/(?:[^/]+/)?ws$';

describe('Vite dev proxy VITE_BACKEND_URL configuration', () => {
  const tempDirs: string[] = [];

  function makeTempEnvDir(): string {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'xmb-vite-env-'));
    tempDirs.push(dir);
    return dir;
  }

  afterEach(() => {
    while (tempDirs.length > 0) {
      const dir = tempDirs.pop();
      if (dir) {
        fs.rmSync(dir, { recursive: true, force: true });
      }
    }
  });

  it('defaults HTTP to http://localhost:2053 and WebSocket to ws://localhost:2053', () => {
    const envDir = makeTempEnvDir();
    const cfg = createViteConfig({ mode: 'development', envDir, procEnv: {} });
    const proxy = cfg.server?.proxy as Record<string, ProxyOptions>;

    expect(DEFAULT_BACKEND_URL).toBe('http://localhost:2053');
    expect(proxy[HTTP_RULE_MAIN]?.target).toBe('http://localhost:2053');
    expect(proxy[HTTP_RULE_ROOT]?.target).toBe('http://localhost:2053');
    expect(proxy[HTTP_RULE_SUBROOT]?.target).toBe('http://localhost:2053');
    expect(proxy[WS_RULE]?.target).toBe('ws://localhost:2053');
    expect(proxy[WS_RULE]?.ws).toBe(true);
  });

  it('applies VITE_BACKEND_URL from process environment to both HTTP and WebSocket rules', () => {
    const envDir = makeTempEnvDir();
    const cfg = createViteConfig({
      mode: 'development',
      envDir,
      procEnv: { VITE_BACKEND_URL: 'https://panel.dev.internal:8443/' },
    });
    const proxy = cfg.server?.proxy as Record<string, ProxyOptions>;

    expect(proxy[HTTP_RULE_MAIN]?.target).toBe('https://panel.dev.internal:8443');
    expect(proxy[HTTP_RULE_ROOT]?.target).toBe('https://panel.dev.internal:8443');
    expect(proxy[HTTP_RULE_SUBROOT]?.target).toBe('https://panel.dev.internal:8443');
    expect(proxy[WS_RULE]?.target).toBe('wss://panel.dev.internal:8443');
    expect(proxy[WS_RULE]?.ws).toBe(true);
  });

  it('loads VITE_BACKEND_URL from .env.local and lets process env override .env.local', () => {
    const envDir = makeTempEnvDir();
    fs.writeFileSync(
      path.join(envDir, '.env.local'),
      'VITE_BACKEND_URL=http://127.0.0.1:12053\n',
      'utf8',
    );

    const fromDotEnvLocal = loadBackendTargets({ mode: 'development', envDir, procEnv: {} });
    expect(fromDotEnvLocal).toEqual({
      httpTarget: 'http://127.0.0.1:12053',
      wsTarget: 'ws://127.0.0.1:12053',
    });

    const overridden = loadBackendTargets({
      mode: 'development',
      envDir,
      procEnv: { VITE_BACKEND_URL: 'https://override.example.com:9443' },
    });
    expect(overridden).toEqual({
      httpTarget: 'https://override.example.com:9443',
      wsTarget: 'wss://override.example.com:9443',
    });
  });

  it('rejects malformed or unsupported VITE_BACKEND_URL protocols without echoing raw URL', () => {
    const rawInvalid = 'not-a-url-with-SecretToken11';
    const rawUnsupported = 'ftp://user:SecretToken22@127.0.0.1:21';

    let invalidMsg = '';
    try {
      resolveBackendTargets(rawInvalid);
    } catch (err) {
      invalidMsg = err instanceof Error ? err.message : String(err);
    }
    expect(invalidMsg).toMatch(/Invalid VITE_BACKEND_URL/);
    expect(invalidMsg).not.toContain(rawInvalid);
    expect(invalidMsg).not.toContain('SecretToken11');

    let unsupportedMsg = '';
    try {
      resolveBackendTargets(rawUnsupported);
    } catch (err) {
      unsupportedMsg = err instanceof Error ? err.message : String(err);
    }
    expect(unsupportedMsg).toMatch(/Unsupported VITE_BACKEND_URL protocol/);
    expect(unsupportedMsg).not.toContain(rawUnsupported);
    expect(unsupportedMsg).not.toContain('SecretToken22');
  });

  it('ignores invalid VITE_BACKEND_URL during production build', () => {
    const envDir = makeTempEnvDir();
    fs.writeFileSync(path.join(envDir, '.env.local'), 'VITE_BACKEND_URL=:::invalid-in-dotenv\n', 'utf8');

    expect(() => createViteConfig({
      command: 'build',
      mode: 'production',
      envDir,
      procEnv: { VITE_BACKEND_URL: 'not a valid url' },
    })).not.toThrow();
  });

  it('preserves path rewrite, SPA bypass, custom plugins, and multi-entry build configuration', () => {
    const envDir = makeTempEnvDir();
    const cfg = createViteConfig({
      mode: 'development',
      envDir,
      procEnv: { VITE_BACKEND_URL: 'http://127.0.0.1:3053' },
    });
    const proxy = cfg.server?.proxy as Record<string, ProxyOptions>;
    const mainProxy = proxy[HTTP_RULE_MAIN];
    const wsProxy = proxy[WS_RULE];

    expect(typeof mainProxy?.rewrite).toBe('function');
    expect(typeof mainProxy?.bypass).toBe('function');
    expect(typeof wsProxy?.rewrite).toBe('function');
    expect(mainProxy?.rewrite?.('/panel/api/nodes/list')).toBe('/panel/api/nodes/list');

    const pluginNames = (cfg.plugins ?? [])
      .flat()
      .map((plugin) => (plugin && typeof plugin === 'object' && 'name' in plugin ? plugin.name : ''))
      .filter(Boolean);
    expect(pluginNames).toContain('xmb-inject-base-path');
    expect(pluginNames).toContain('xmb-rocket-loader-opt-out');

    expect(cfg.build?.outDir?.endsWith(path.join('internal', 'web', 'dist'))).toBe(true);
    const rollupInput = cfg.build?.rollupOptions?.input as Record<string, string>;
    expect(rollupInput.index.endsWith('index.html')).toBe(true);
    expect(rollupInput.login.endsWith('login.html')).toBe(true);
  });
});
