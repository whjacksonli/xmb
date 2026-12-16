import {
  Activity,
  ArrowLeftRight,
  LogOut,
  Moon,
  Network,
  Search,
  Server,
  Settings,
  Sun,
  Users,
} from 'lucide-react';
import { NavLink } from 'react-router-dom';
import { useTheme } from './theme';
import { Button } from '@/components/ui/button';
import { cn } from '@/components/ui/utils';
import { HttpUtil } from '@/utils';
import { getPanelBasePath } from '@/lib/runtime-globals';

const NAV_ITEMS = [
  { to: '/', label: '总览', icon: Activity, end: true },
  { to: '/topology', label: '节点图', icon: Network, end: false },
  { to: '/nodes', label: '节点', icon: Server, end: false },
  { to: '/forwards', label: '转发', icon: ArrowLeftRight, end: false },
  { to: '/users', label: '用户', icon: Users, end: false },
  { to: '/settings', label: '设置', icon: Settings, end: false },
] as const;

export function TopNav({ onOpenPalette }: { onOpenPalette: () => void }) {
  const { isDark, toggleTheme } = useTheme();

  const handleLogout = async () => {
    await HttpUtil.post('/logout', undefined, { silent: true });
    window.location.replace(getPanelBasePath());
  };

  return (
    <header className="sticky top-0 z-40 border-b border-[color:var(--xmb-border)] bg-[color:var(--xmb-card)] backdrop-blur-xl">
      <div className="mx-auto flex h-14 max-w-7xl items-center justify-between gap-3 px-4 sm:px-6">
        <div className="flex items-center gap-6">
          <NavLink
            to="/"
            className="flex items-center gap-2 text-base font-bold tracking-tight text-[color:var(--xmb-text)]"
          >
            <span className="inline-flex h-6 w-6 items-center justify-center rounded-lg bg-[color:var(--xmb-inbound)] text-xs font-black text-white shadow-xs">
              ◉
            </span>
            <span>XMB</span>
          </NavLink>

          <nav aria-label="主导航" className="hidden items-center gap-1 md:flex">
            {NAV_ITEMS.map((item) => {
              const Icon = item.icon;
              return (
                <NavLink
                  key={item.to}
                  to={item.to}
                  end={item.end}
                  className={({ isActive }) =>
                    cn(
                      'inline-flex items-center gap-1.5 rounded-[10px] px-3 py-1.5 text-sm font-medium transition-colors',
                      isActive
                        ? 'bg-[color:var(--xmb-inbound)]/14 text-[color:var(--xmb-inbound)]'
                        : 'text-[color:var(--xmb-text-muted)] hover:bg-[color:var(--xmb-card-inner)] hover:text-[color:var(--xmb-text)]',
                    )
                  }
                >
                  <Icon className="h-4 w-4" />
                  <span>{item.label}</span>
                </NavLink>
              );
            })}
          </nav>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onOpenPalette}
            className="xmb-inner hidden items-center gap-2 px-3 py-1.5 text-xs text-[color:var(--xmb-text-muted)] hover:text-[color:var(--xmb-text)] sm:inline-flex cursor-pointer"
          >
            <Search className="h-3.5 w-3.5" />
            <span>搜索跳转</span>
            <kbd className="rounded bg-[color:var(--xmb-card)] px-1.5 py-0.5 text-[10px] font-semibold">
              ⌘K
            </kbd>
          </button>

          <Button
            variant="ghost"
            size="icon"
            aria-label={isDark ? '切换到浅色模式' : '切换到深色模式'}
            title={isDark ? '切换到浅色模式' : '切换到深色模式'}
            onClick={toggleTheme}
          >
            {isDark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
          </Button>

          <Button
            variant="ghost"
            size="icon"
            aria-label="退出登录"
            title="退出登录"
            onClick={handleLogout}
          >
            <LogOut className="h-4 w-4" />
          </Button>
        </div>
      </div>

      <nav
        aria-label="移动端导航"
        className="flex items-center gap-1 overflow-x-auto border-t border-[color:var(--xmb-border-subtle)] px-4 py-1.5 md:hidden"
      >
        {NAV_ITEMS.map((item) => {
          const Icon = item.icon;
          return (
            <NavLink
              key={item.to}
              to={item.to}
              end={item.end}
              className={({ isActive }) =>
                cn(
                  'inline-flex shrink-0 items-center gap-1 rounded-lg px-2.5 py-1 text-xs font-medium',
                  isActive
                    ? 'bg-[color:var(--xmb-inbound)]/15 text-[color:var(--xmb-inbound)]'
                    : 'text-[color:var(--xmb-text-muted)]',
                )
              }
            >
              <Icon className="h-3.5 w-3.5" />
              <span>{item.label}</span>
            </NavLink>
          );
        })}
      </nav>
    </header>
  );
}
