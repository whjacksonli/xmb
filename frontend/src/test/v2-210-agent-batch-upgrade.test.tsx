import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { renderWithProviders } from './test-utils';
import { queryClient } from '@/queryClient';
import { HttpUtil } from '@/utils';
import { EXAMPLES } from '@/generated/examples';
import type { Node } from '@/generated/zod';
import NodesPage from '@/features/nodes/NodesPage';
import { NodeAgentLogsTab } from '@/features/nodes/NodeAgentLogsTab';

function makeNode(overrides: Partial<Node>): Node {
  return {
    ...(EXAMPLES.Node as Node),
    mode: 'agent',
    enable: true,
    status: 'online',
    agentVersion: '2.0.10',
    agentLatestVersion: '2.1.0',
    agentUpgradeState: '',
    agentUpgradeTarget: '',
    agentUpgradeError: '',
    ...overrides,
  };
}

describe('Agent 分批升级前端交互', () => {
  beforeEach(() => {
    queryClient.clear();
    vi.restoreAllMocks();
  });

  it('在节点页打开分批升级弹窗、选择节点、查看跳过/失败/回滚原因并重试失败项', async () => {
    const nodes: Node[] = [
      makeNode({ id: 1, name: '主控', mode: 'local', agentVersion: '', agentLatestVersion: '' }),
      makeNode({ id: 2, name: 'jp-ok', status: 'online', agentVersion: '2.0.10' }),
      makeNode({ id: 3, name: 'sg-rollback', status: 'online', agentVersion: '2.0.10' }),
      makeNode({ id: 4, name: 'hk-offline', status: 'offline', agentVersion: '2.0.10' }),
      makeNode({ id: 5, name: 'us-disabled', enable: false, status: 'offline', agentVersion: '2.0.10' }),
      makeNode({
        id: 6,
        name: 'eu-old',
        status: 'online',
        agentVersion: '2.0.2',
        agentUpgradeState: 'unsupported',
      }),
    ];

    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/nodes/list') {
        return { success: true, msg: '', obj: nodes };
      }
      if (url === '/panel/api/nodes/upgradeAgentsStatus') {
        return {
          success: true,
          msg: '',
          obj: {
            batchId: '',
            targetVersion: '',
            state: 'completed',
            concurrencyLimit: 3,
            activeSlots: 0,
            queuedSlots: 0,
            total: 0,
            queued: 0,
            upgrading: 0,
            restarting: 0,
            verifying: 0,
            succeeded: 0,
            failed: 0,
            skipped: 0,
            unsupported: 0,
            startedAt: 0,
            items: [],
          },
        };
      }
      return { success: true, msg: '', obj: [] };
    });

    const postSpy = vi.spyOn(HttpUtil, 'post').mockImplementation(async (url: string) => {
      if (url === '/panel/api/nodes/upgradeAgentsBatch') {
        return {
          success: true,
          msg: '已启动 Agent 分批升级任务',
          obj: {
            batchId: 'agb-1',
            targetVersion: '2.1.0',
            state: 'completed',
            concurrencyLimit: 3,
            activeSlots: 0,
            queuedSlots: 0,
            total: 4,
            queued: 0,
            upgrading: 0,
            restarting: 0,
            verifying: 0,
            succeeded: 1,
            failed: 1,
            skipped: 1,
            unsupported: 1,
            startedAt: 1735689600,
            finishedAt: 1735689660,
            items: [
              {
                nodeId: 2,
                nodeName: 'jp-ok',
                fromVersion: '2.0.10',
                targetVersion: '2.1.0',
                status: 'succeeded',
              },
              {
                nodeId: 3,
                nodeName: 'sg-rollback',
                fromVersion: '2.0.10',
                targetVersion: '2.1.0',
                status: 'failed',
                rolledBack: true,
                reason: '新版本 2.1.0 未能连回主控，已自动回滚到 2.0.10',
              },
              {
                nodeId: 4,
                nodeName: 'hk-offline',
                fromVersion: '2.0.10',
                targetVersion: '2.1.0',
                status: 'skipped',
                reason: '节点离线',
              },
              {
                nodeId: 6,
                nodeName: 'eu-old',
                fromVersion: '2.0.2',
                targetVersion: '2.1.0',
                status: 'unsupported',
                reason: '该 Agent 版本过旧，不支持远程升级，请在被控 VPS 上重跑一次安装命令',
              },
            ],
          },
        };
      }
      if (url === '/panel/api/nodes/upgradeAgentsBatch/retry') {
        return {
          success: true,
          msg: '已重新派发失败节点进行分批升级',
          obj: {
            batchId: 'agb-2',
            targetVersion: '2.1.0',
            state: 'running',
            concurrencyLimit: 3,
            activeSlots: 1,
            queuedSlots: 0,
            total: 1,
            queued: 0,
            upgrading: 0,
            restarting: 0,
            verifying: 1,
            succeeded: 0,
            failed: 0,
            skipped: 0,
            unsupported: 0,
            startedAt: 1735689700,
            items: [
              {
                nodeId: 3,
                nodeName: 'sg-rollback',
                fromVersion: '2.0.10',
                targetVersion: '2.1.0',
                status: 'verifying',
              },
            ],
          },
        };
      }
      return { success: true, msg: 'ok', obj: null };
    });

    renderWithProviders(
      <MemoryRouter>
        <NodesPage />
      </MemoryRouter>,
    );

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /批量升级 Agent/ })).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: /批量升级 Agent/ }));

    await waitFor(() => {
      expect(screen.getByText('Agent 分批升级')).toBeTruthy();
      expect(screen.getByText('并发名额 0 / 3')).toBeTruthy();
    });

    expect(screen.getByText('离线（将跳过）')).toBeTruthy();
    expect(screen.getByText('已停用（将跳过）')).toBeTruthy();
    expect(screen.getByText('版本过旧不支持远程升级')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: /开始分批升级 \(2\)/ }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('/panel/api/nodes/upgradeAgentsBatch', {
        nodeIds: [2, 3],
      });
      expect(screen.getByText('已自动回滚')).toBeTruthy();
      expect(screen.getByText(/回滚原因：新版本 2\.1\.0 未能连回主控/)).toBeTruthy();
      expect(screen.getByText('跳过原因：节点离线')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: '重试失败项 (1)' }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('/panel/api/nodes/upgradeAgentsBatch/retry', {
        batchId: 'agb-1',
      });
      expect(screen.getByText('20 秒稳定确认中')).toBeTruthy();
    });
  });

  it('NodeAgentLogsTab 正确展示 20 秒稳定确认中的状态', () => {
    vi.spyOn(HttpUtil, 'get').mockResolvedValue({
      success: true,
      msg: '',
      obj: { lines: [], offline: false },
    });

    renderWithProviders(
      <NodeAgentLogsTab
        node={makeNode({
          id: 9,
          name: 'jp-verifying',
          agentUpgradeState: 'verifying',
          agentUpgradeTarget: '2.1.0',
        })}
        onOpenInstallModal={() => {}}
        onRotateToken={() => {}}
        onRestartXray={async () => {}}
        restartingXray={false}
      />,
    );

    expect(screen.getByText('新版本已重连，正在 20 秒稳定确认')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Agent 升级中…' }).hasAttribute('disabled')).toBe(
      true,
    );
  });
});
