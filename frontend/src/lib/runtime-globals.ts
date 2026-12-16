function readMetaBasePath(): string | null {
  if (typeof document === 'undefined') return null;
  return document.querySelector('meta[name="base-path"]')?.getAttribute('content') || null;
}

export function getRawPanelBasePath(): string {
  if (typeof window !== 'undefined') {
    if (typeof window.XMB_BASE_PATH === 'string' && window.XMB_BASE_PATH !== '') {
      return window.XMB_BASE_PATH;
    }
    if (typeof window.X_UI_BASE_PATH === 'string' && window.X_UI_BASE_PATH !== '') {
      return window.X_UI_BASE_PATH;
    }
  }
  return readMetaBasePath() || '';
}

export function getPanelBasePath(): string {
  return getRawPanelBasePath() || '/';
}

export function getPanelBasePathPrefix(): string {
  const raw = getRawPanelBasePath();
  if (!raw || raw === '/') return '';
  return raw.replace(/\/+$/, '');
}

export function getPanelVersion(): string {
  if (typeof window === 'undefined') return '';
  if (typeof window.XMB_CUR_VER === 'string' && window.XMB_CUR_VER !== '') {
    return window.XMB_CUR_VER;
  }
  if (typeof window.X_UI_CUR_VER === 'string' && window.X_UI_CUR_VER !== '') {
    return window.X_UI_CUR_VER;
  }
  return '';
}

export function getPanelDbType(): string {
  if (typeof window === 'undefined') return '';
  if (typeof window.XMB_DB_TYPE === 'string' && window.XMB_DB_TYPE !== '') {
    return window.XMB_DB_TYPE;
  }
  if (typeof window.X_UI_DB_TYPE === 'string' && window.X_UI_DB_TYPE !== '') {
    return window.X_UI_DB_TYPE;
  }
  return '';
}
