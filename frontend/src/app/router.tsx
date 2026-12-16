import { lazy, Suspense, type ReactNode } from 'react';
import { createBrowserRouter, Navigate, type RouteObject } from 'react-router-dom';
import { AppLayout } from './AppLayout';
import { getPanelBasePathPrefix } from '@/lib/runtime-globals';

const OverviewPage = lazy(() => import('@/features/overview/OverviewPage'));
const TopologyPage = lazy(() => import('@/features/topology/TopologyPage'));
const NodesPage = lazy(() => import('@/features/nodes/NodesPage'));
const NodeDetailPage = lazy(() => import('@/features/nodes/NodeDetailPage'));
const ForwardsPage = lazy(() => import('@/features/forwards/ForwardsPage'));
const UsersPage = lazy(() => import('@/features/users/UsersPage'));
const SettingsPage = lazy(() => import('@/features/settings/SettingsPage'));

function withSuspense(node: ReactNode) {
  return (
    <Suspense
      fallback={
        <div className="xmb-glass flex h-48 items-center justify-center text-sm text-[color:var(--xmb-text-muted)]">
          正在加载页面…
        </div>
      }
    >
      {node}
    </Suspense>
  );
}

const routes: RouteObject[] = [
  {
    path: '/',
    element: <AppLayout />,
    children: [
      { index: true, element: withSuspense(<OverviewPage />) },
      { path: 'topology', element: withSuspense(<TopologyPage />) },
      { path: 'nodes', element: withSuspense(<NodesPage />) },
      { path: 'nodes/:id', element: withSuspense(<NodeDetailPage />) },
      { path: 'nodes/:id/:tab', element: withSuspense(<NodeDetailPage />) },
      { path: 'forwards', element: withSuspense(<ForwardsPage />) },
      { path: 'users', element: withSuspense(<UsersPage />) },
      { path: 'clients', element: <Navigate to="/users" replace /> },
      { path: 'inbounds', element: <Navigate to="/nodes" replace /> },
      { path: 'settings', element: withSuspense(<SettingsPage />) },
      { path: '*', element: <Navigate to="/" replace /> },
    ],
  },
];

function computeBasename(): string {
  return `${getPanelBasePathPrefix()}/panel`;
}

export const router = createBrowserRouter(routes, {
  basename: computeBasename(),
});
