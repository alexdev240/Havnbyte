import { useState, type ReactNode } from 'react';
import { NavLink, useLocation } from 'react-router-dom';
import {
  Activity,
  ArrowLeftRight,
  Bell,
  Database,
  FileText,
  Home,
  KeyRound,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Settings,
  Sun,
  X,
} from 'lucide-react';
import { cn } from '@/lib/utils';
import { useTheme } from '@/lib/theme';
import { Button } from './ui';

interface NavItem {
  to: string;
  label: string;
  icon: typeof Home;
  mobileBar?: boolean;
}

const NAV_ITEMS: NavItem[] = [
  { to: '/', label: 'Overview', icon: Home, mobileBar: true },
  { to: '/buckets', label: 'Buckets', icon: Database, mobileBar: true },
  { to: '/files', label: 'Files', icon: FileText, mobileBar: true },
  { to: '/transfers', label: 'Transfers', icon: ArrowLeftRight, mobileBar: true },
  { to: '/keys', label: 'Access Keys', icon: KeyRound },
  { to: '/activity', label: 'Activity', icon: Activity },
  { to: '/settings', label: 'Settings', icon: Settings, mobileBar: true },
];

export function Layout({
  children,
  activeTransferCount,
  openIncidentCount,
  status,
  onLogout,
}: {
  children: ReactNode;
  activeTransferCount: number;
  openIncidentCount: number;
  status: string;
  onLogout: () => void;
}) {
  const [collapsed, setCollapsed] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const { resolved, toggle } = useTheme();
  const location = useLocation();

  const currentItem = NAV_ITEMS.find((n) => (n.to === '/' ? location.pathname === '/' : location.pathname.startsWith(n.to)));

  const statusLabel =
    status === 'healthy' ? 'Gateway online' : status === 'degraded' ? 'Gateway degraded' : status === 'warning' ? 'Attention needed' : 'Setup required';
  const statusDot =
    status === 'healthy' ? 'bg-success' : status === 'degraded' ? 'bg-danger' : 'bg-warning';

  return (
    <div className="flex min-h-screen bg-canvas text-text-primary">
      {/* Desktop collapsible sidebar */}
      <aside
        className={cn(
          'hidden border-r border-border-subtle bg-surface md:flex md:flex-col md:justify-between md:transition-[width] md:duration-200',
          collapsed ? 'md:w-16' : 'md:w-56',
        )}
      >
        <div>
          <div className="flex h-14 items-center gap-2.5 px-4">
            <img src="/logo-64.png" alt="Havnbyte" width={26} height={26} className="shrink-0" />
            {!collapsed && <span className="text-base font-semibold tracking-tight">Havnbyte</span>}
          </div>
          <nav className="mt-2 flex flex-col gap-1 px-2" aria-label="Main navigation">
            {NAV_ITEMS.map((item) => {
              const Icon = item.icon;
              return (
                <NavLink
                  key={item.to}
                  to={item.to}
                  end={item.to === '/'}
                  title={collapsed ? item.label : undefined}
                  className={({ isActive }) =>
                    cn(
                      'flex h-9 items-center gap-3 rounded-lg px-2.5 text-sm font-medium transition-colors',
                      isActive ? 'bg-accent-soft text-accent' : 'text-text-secondary hover:bg-surface-hover hover:text-text-primary',
                    )
                  }
                >
                  <Icon className="h-4 w-4 shrink-0" aria-hidden />
                  {!collapsed && <span className="truncate">{item.label}</span>}
                  {!collapsed && item.to === '/transfers' && activeTransferCount > 0 && (
                    <span className="ml-auto rounded-full bg-accent px-1.5 py-0.5 text-[10px] font-semibold text-white tabular-nums dark:text-zinc-950">
                      {activeTransferCount}
                    </span>
                  )}
                </NavLink>
              );
            })}
          </nav>
        </div>

        <div className="border-t border-border-subtle p-3">
          <div className={cn('flex items-center gap-2 text-xs text-text-secondary', collapsed && 'justify-center')}>
            <span className={cn('h-2 w-2 shrink-0 rounded-full', statusDot)} aria-hidden />
            {!collapsed && <span className="truncate">{statusLabel}</span>}
          </div>
          <Button
            variant="ghost"
            size="sm"
            onClick={onLogout}
            className={cn('mt-2 w-full', collapsed ? 'px-0' : 'justify-start')}
            title="Sign out"
          >
            <LogOut className="h-3.5 w-3.5" aria-hidden />
            {!collapsed && <span>Sign out</span>}
          </Button>
        </div>
      </aside>

      {/* Mobile slide-out drawer */}
      {drawerOpen && (
        <div className="fixed inset-0 z-50 flex md:hidden" role="dialog" aria-modal="true" aria-label="Navigation menu">
          <div className="fixed inset-0 bg-black/50" onClick={() => setDrawerOpen(false)} />
          <div className="relative z-10 flex w-64 flex-col justify-between border-r border-border-subtle bg-surface p-4">
            <div>
              <div className="mb-4 flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <img src="/logo-64.png" alt="Havnbyte" width={24} height={24} />
                  <span className="text-base font-semibold">Havnbyte</span>
                </div>
                <Button variant="ghost" size="icon" onClick={() => setDrawerOpen(false)} aria-label="Close menu">
                  <X className="h-4 w-4" />
                </Button>
              </div>
              <nav className="flex flex-col gap-1">
                {NAV_ITEMS.map((item) => {
                  const Icon = item.icon;
                  return (
                    <NavLink
                      key={item.to}
                      to={item.to}
                      end={item.to === '/'}
                      onClick={() => setDrawerOpen(false)}
                      className={({ isActive }) =>
                        cn(
                          'flex h-10 items-center gap-3 rounded-lg px-3 text-sm font-medium',
                          isActive ? 'bg-accent-soft text-accent' : 'text-text-secondary hover:bg-surface-hover',
                        )
                      }
                    >
                      <Icon className="h-4 w-4" aria-hidden />
                      <span>{item.label}</span>
                      {item.to === '/transfers' && activeTransferCount > 0 && (
                        <span className="ml-auto rounded-full bg-accent px-1.5 py-0.5 text-[10px] font-semibold text-white tabular-nums dark:text-zinc-950">
                          {activeTransferCount}
                        </span>
                      )}
                    </NavLink>
                  );
                })}
              </nav>
            </div>
            <div className="border-t border-border-subtle pt-3">
              <div className="mb-2 flex items-center gap-2 text-xs text-text-secondary">
                <span className={cn('h-2 w-2 rounded-full', statusDot)} aria-hidden />
                <span>{statusLabel}</span>
              </div>
              <Button variant="secondary" size="sm" onClick={onLogout} className="w-full justify-start">
                <LogOut className="h-3.5 w-3.5" aria-hidden />
                Sign out
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Main content area */}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-border-subtle bg-canvas/90 px-4 backdrop-blur-sm md:px-6">
          <div className="flex items-center gap-2">
            <Button variant="ghost" size="icon" className="md:hidden" onClick={() => setDrawerOpen(true)} aria-label="Open menu">
              <Menu className="h-4 w-4" />
            </Button>
            <Button
              variant="ghost"
              size="icon"
              className="hidden md:inline-flex"
              onClick={() => setCollapsed((c) => !c)}
              aria-label={collapsed ? 'Expand sidebar' : 'Collapse sidebar'}
            >
              {collapsed ? <PanelLeftOpen className="h-4 w-4" /> : <PanelLeftClose className="h-4 w-4" />}
            </Button>
            <div className="flex items-center gap-2 md:hidden">
              <img src="/logo-64.png" alt="Havnbyte" width={22} height={22} />
              <span className="text-sm font-semibold">Havnbyte</span>
            </div>
            <div className="hidden items-center gap-1.5 text-xs text-text-muted md:flex">
              <span>Workspace</span>
              <span>/</span>
              <span className="text-text-primary">{currentItem?.label ?? 'Overview'}</span>
            </div>
          </div>

          <div className="flex items-center gap-1">
            <Button variant="ghost" size="icon" onClick={toggle} aria-label={`Switch to ${resolved === 'dark' ? 'light' : 'dark'} theme`}>
              {resolved === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </Button>
            <NavLink to="/activity" className="relative inline-flex h-8 w-8 items-center justify-center rounded-lg text-text-secondary hover:bg-surface-hover hover:text-text-primary" aria-label="Incidents and activity">
              <Bell className="h-4 w-4" />
              {openIncidentCount > 0 && (
                <span className="absolute top-1 right-1 h-2 w-2 rounded-full bg-danger" aria-hidden />
              )}
            </NavLink>
          </div>
        </header>

        <main className="mx-auto w-full max-w-6xl flex-1 px-4 pt-6 pb-24 md:px-8 md:pb-10">
          {children}
        </main>
      </div>

      {/* Mobile bottom tab bar matching reference design */}
      <nav className="fixed right-0 bottom-0 left-0 z-30 flex h-16 items-center justify-around border-t border-border-subtle bg-surface/95 px-1 backdrop-blur-sm md:hidden" aria-label="Mobile navigation">
        {NAV_ITEMS.filter((i) => i.mobileBar).map((item) => {
          const Icon = item.icon;
          return (
            <NavLink
              key={item.to}
              to={item.to}
              end={item.to === '/'}
              className={({ isActive }) =>
                cn(
                  'relative flex flex-1 flex-col items-center justify-center gap-1 py-1.5 text-[11px] font-medium',
                  isActive ? 'text-accent' : 'text-text-muted',
                )
              }
            >
              <Icon className="h-5 w-5" aria-hidden />
              <span>{item.label}</span>
              {item.to === '/transfers' && activeTransferCount > 0 && (
                <span className="absolute top-1 right-3 rounded-full bg-accent px-1 text-[9px] font-semibold text-white tabular-nums dark:text-zinc-950">
                  {activeTransferCount}
                </span>
              )}
            </NavLink>
          );
        })}
      </nav>
    </div>
  );
}
