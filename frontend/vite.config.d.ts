import type { UserConfig, UserConfigExport } from 'vite';

export interface BackendTargets {
  httpTarget: string;
  wsTarget: string;
}

export interface LoadBackendTargetsOptions {
  command?: 'serve' | 'build';
  mode?: string;
  envDir?: string;
  procEnv?: Record<string, string | undefined>;
}

export declare const DEFAULT_BACKEND_URL: string;
export declare function resolveBackendTargets(rawValue?: string): BackendTargets;
export declare function loadBackendTargets(options?: LoadBackendTargetsOptions): BackendTargets;
export declare function createViteConfig(options?: LoadBackendTargetsOptions): UserConfig;

declare const config: UserConfigExport;
export default config;
