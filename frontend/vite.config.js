import { defineConfig, loadEnv } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import fs from 'node:fs';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';

const rootDir = import.meta.dirname;
const outDir = path.resolve(rootDir, '../internal/web/dist');
export const DEFAULT_BACKEND_URL = 'http://localhost:2053';

export function resolveBackendTargets(rawValue) {
  const trimmed = typeof rawValue === 'string' ? rawValue.trim() : '';
  const candidate = trimmed || DEFAULT_BACKEND_URL;
  let parsed;
  try {
    parsed = new URL(candidate);
  } catch (_e) {
    throw new Error('Invalid VITE_BACKEND_URL: expected a valid http(s) or ws(s) URL');
  }
  if (!['http:', 'https:', 'ws:', 'wss:'].includes(parsed.protocol)) {
    throw new Error('Unsupported VITE_BACKEND_URL protocol: expected http, https, ws, or wss');
  }
  const cleanPath = parsed.pathname.replace(/\/+$/, '');
  const httpProtocol = parsed.protocol === 'https:' || parsed.protocol === 'wss:' ? 'https:' : 'http:';
  const wsProtocol = httpProtocol === 'https:' ? 'wss:' : 'ws:';
  return {
    httpTarget: `${httpProtocol}//${parsed.host}${cleanPath}`,
    wsTarget: `${wsProtocol}//${parsed.host}${cleanPath}`,
  };
}

export function loadBackendTargets({
  mode = 'development',
  envDir = rootDir,
  procEnv = process.env,
} = {}) {
  if (procEnv && Object.hasOwn(procEnv, 'VITE_BACKEND_URL')) {
    const fromProc = typeof procEnv.VITE_BACKEND_URL === 'string' ? procEnv.VITE_BACKEND_URL.trim() : '';
    if (fromProc !== '') {
      return resolveBackendTargets(fromProc);
    }
  }
  const hadGlobal = Object.hasOwn(process.env, 'VITE_BACKEND_URL');
  const savedGlobal = process.env.VITE_BACKEND_URL;
  try {
    if (hadGlobal) {
      delete process.env.VITE_BACKEND_URL;
    }
    const loaded = loadEnv(mode, envDir, 'VITE_');
    return resolveBackendTargets(loaded.VITE_BACKEND_URL);
  } finally {
    if (hadGlobal) {
      process.env.VITE_BACKEND_URL = savedGlobal;
    }
  }
}

function resolveDBPath() {
  const envFolder = Object.hasOwn(process.env, 'XMB_DB_FOLDER')
    ? process.env.XMB_DB_FOLDER
    : process.env.XUI_DB_FOLDER;
  if (envFolder) {
    const abs = path.isAbsolute(envFolder)
      ? envFolder
      : path.resolve(rootDir, '..', envFolder);
    const xmbCandidate = path.join(abs, 'xmb.db');
    if (fs.existsSync(xmbCandidate)) return xmbCandidate;
    const legacyCandidate = path.join(abs, 'x-ui.db');
    if (fs.existsSync(legacyCandidate)) return legacyCandidate;
    return xmbCandidate;
  }
  const repoSubDB = path.resolve(rootDir, '..', 'xmb', 'xmb.db');
  if (fs.existsSync(repoSubDB)) return repoSubDB;
  const repoDB = path.resolve(rootDir, '..', 'xmb.db');
  if (fs.existsSync(repoDB)) return repoDB;
  return '/etc/xmb/xmb.db';
}

const PANEL_API_PREFIXES = ['panel/api/', 'panel/csrf-token'];

let cachedBasePath = '/';

function readBasePathFromDB() {
  const dbPath = resolveDBPath();
  let db;
  try {
    db = new DatabaseSync(dbPath, { readOnly: true });
  } catch (_e) {
    return '/';
  }
  try {
    const row = db.prepare('SELECT value FROM settings WHERE key = ?').get('webBasePath');
    let value = row && typeof row.value === 'string' ? row.value : '/';
    if (!value.startsWith('/')) value = '/' + value;
    if (!value.endsWith('/')) value += '/';
    return value;
  } catch (_e) {
    return '/';
  } finally {
    db.close();
  }
}

function refreshBasePath() {
  cachedBasePath = readBasePathFromDB();
  return cachedBasePath;
}

function readPanelVersion() {
  try {
    const versionFile = path.resolve(rootDir, '..', 'internal', 'config', 'version');
    return fs.readFileSync(versionFile, 'utf8').trim();
  } catch (_e) {
    return '';
  }
}

function injectBasePathPlugin() {
  return {
    name: 'xmb-inject-base-path',
    apply: 'serve',
    transformIndexHtml(html) {
      const basePath = refreshBasePath();
      const escaped = basePath.replace(/\\/g, '\\\\').replace(/"/g, '\\"');
      const version = readPanelVersion().replace(/\\/g, '\\\\').replace(/"/g, '\\"');
      const tag = `<script>window.XMB_BASE_PATH="${escaped}";window.X_UI_BASE_PATH=window.XMB_BASE_PATH;window.XMB_CUR_VER="${version}";window.X_UI_CUR_VER=window.XMB_CUR_VER;</script>`;
      return html.replace('</head>', `${tag}</head>`);
    },
  };
}

function rocketLoaderOptOutPlugin() {
  return {
    name: 'xmb-rocket-loader-opt-out',
    apply: 'build',
    transformIndexHtml(html) {
      return html.replaceAll('<script ', '<script data-cfasync="false" ');
    },
  };
}

function bypassMigratedRoute(req) {
  if (req.method !== 'GET') return undefined;
  const url = req.url.split('?')[0];
  const basePath = refreshBasePath();

  if (url === basePath) return '/login.html';

  if (url.startsWith(basePath)) {
    const stripped = url.slice(basePath.length);
    for (const prefix of PANEL_API_PREFIXES) {
      if (prefix.endsWith('/')) {
        if (stripped.startsWith(prefix)) return undefined;
      } else if (stripped === prefix || stripped.startsWith(prefix + '/')) {
        return undefined;
      }
    }
    if (stripped === 'panel' || stripped === 'panel/' || stripped.startsWith('panel/')) {
      return '/index.html';
    }
  }
  return undefined;
}

function rewriteToBackend(p) {
  if (cachedBasePath === '/' || p.startsWith(cachedBasePath)) return p;
  return cachedBasePath + p.replace(/^\//, '');
}

function makeBackendProxy(target) {
  return {
    target,
    changeOrigin: true,
    rewrite: rewriteToBackend,
    bypass: bypassMigratedRoute,
    configure(proxy) {
      let warned = false;
      proxy.on('error', (err, req) => {
        const codes = new Set();
        if (err && err.code) codes.add(err.code);
        if (err && Array.isArray(err.errors)) {
          for (const inner of err.errors) {
            if (inner && inner.code) codes.add(inner.code);
          }
        }
        const offline = codes.has('ECONNREFUSED') || codes.has('ECONNRESET');
        if (offline) {
          if (!warned) {
            warned = true;
            console.warn(
              `[proxy] backend ${target} is not reachable — start the Go server (e.g. \`go run main.go\`) to forward ${req?.url || 'requests'}.`,
            );
          }
          return;
        }
        console.error('[proxy]', err);
      });
    },
  };
}

export function createViteConfig({
  command = 'serve',
  mode = 'development',
  envDir = rootDir,
  procEnv = process.env,
} = {}) {
  const { httpTarget, wsTarget } = command === 'serve'
    ? loadBackendTargets({ mode, envDir, procEnv })
    : resolveBackendTargets(DEFAULT_BACKEND_URL);
  return {
    plugins: [tailwindcss(), react(), injectBasePathPlugin(), rocketLoaderOptOutPlugin()],
    resolve: {
      alias: {
        '@': path.resolve(rootDir, 'src'),
      },
    },
    experimental: {
      renderBuiltUrl(filename, { hostType }) {
        if (hostType === 'js') {
          return {
            runtime: `((window.XMB_BASE_PATH||window.X_UI_BASE_PATH||'/')+${JSON.stringify(filename)})`,
          };
        }
        return undefined;
      },
    },
    build: {
      outDir,
      emptyOutDir: true,
      target: 'es2020',
      chunkSizeWarningLimit: 1500,
      rollupOptions: {
        input: {
          index: path.resolve(rootDir, 'index.html'),
          login: path.resolve(rootDir, 'login.html'),
        },
        output: {
          manualChunks(id) {
            if (!id.includes('node_modules')) return undefined;
            if (
              id.includes('/node_modules/react/')
              || id.includes('/node_modules/react-dom/')
              || id.includes('/node_modules/scheduler/')
            ) return 'vendor-react';
            if (id.includes('/node_modules/@radix-ui/')) return 'vendor-radix';
            if (id.includes('/node_modules/@xyflow/')) return 'vendor-xyflow';
            if (id.includes('/node_modules/recharts/') || id.includes('/node_modules/d3-')) return 'vendor-charts';
            if (
              id.includes('/node_modules/codemirror/')
              || id.includes('/node_modules/@codemirror/')
              || id.includes('/node_modules/@lezer/')
            ) return 'vendor-codemirror';
            if (id.includes('/node_modules/lucide-react/')) return 'vendor-icons';
            if (id.includes('/node_modules/@tanstack/')) return 'vendor-tanstack';
            if (id.includes('/node_modules/react-router')) return 'vendor-router';
            if (id.includes('/node_modules/otpauth/')) return 'vendor-otpauth';
            if (id.includes('dayjs')) return 'vendor-dayjs';
            return 'vendor';
          },
        },
      },
    },
    server: {
      port: 5173,
      strictPort: true,
      proxy: {
        '^/(?:[^/]+/)?(login|logout|getTwoFactorEnable|csrf-token|panel|server)(?:/|$)': makeBackendProxy(httpTarget),
        '^/$': makeBackendProxy(httpTarget),
        '^/[^/]+/$': makeBackendProxy(httpTarget),
        '^/(?:[^/]+/)?ws$': {
          target: wsTarget,
          ws: true,
          changeOrigin: true,
          rewrite: rewriteToBackend,
        },
      },
    },
  };
}

export default defineConfig(({ command, mode }) => createViteConfig({ command, mode }));
