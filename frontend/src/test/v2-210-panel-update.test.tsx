import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { queryClient } from '@/queryClient';
import { HttpUtil } from '@/utils';
import { PanelUpdateCard } from '@/features/settings/PanelUpdateCard';

describe('主控在线升级与状态回退展示', () => {
  beforeEach(() => {
    queryClient.clear();
    vi.restoreAllMocks();
  });

  it('查询版本与状态并展示阶段、失败原因、回退状态、备份路径和恢复提示', async () => {
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/server/getPanelUpdateInfo') {
        return {
          success: true,
          msg: '',
          obj: {
            channel: 'stable',
            currentVersion: '2.0.10',
            latestVersion: 'v2.1.0',
            updateAvailable: true,
          },
        };
      }
      if (url === '/panel/api/server/getUpdateStatus') {
        return {
          success: true,
          msg: '',
          obj: {
            runId: '1735689600123456789',
            state: 'failed',
            exitCode: 2,
            finishedAt: 1735689612,
            phase: 'migrate',
            reason: '数据库迁移失败，xmb 已保持停止且未自动回滚或覆盖数据库',
            rollbackState: 'manual_required',
            backupPath: '/var/backups/xmb/upgrade-20261216-120000',
            recoveryHint: '请查看 /var/backups/xmb/upgrade-20261216-120000/RESTORE.txt 按步骤恢复',
            targetVersion: 'v2.1.0',
            updatedAt: 1735689612,
          },
        };
      }
      return { success: true, msg: '', obj: null };
    });

    renderWithProviders(<PanelUpdateCard />);

    await waitFor(() => {
      expect(screen.getByText('发现新版本 v2.1.0')).toBeTruthy();
      expect(screen.getByText('升级失败')).toBeTruthy();
      expect(screen.getByText('阶段：执行数据库迁移')).toBeTruthy();
      expect(screen.getByText('需按备份手动恢复')).toBeTruthy();
    });

    expect(screen.getByText(/runId: 1735689600123456789/)).toBeTruthy();
    expect(screen.getByText(/数据库迁移失败，xmb 已保持停止且未自动回滚或覆盖数据库/)).toBeTruthy();
    expect(screen.getByText('备份目录：/var/backups/xmb/upgrade-20261216-120000')).toBeTruthy();
    expect(screen.getByText(/RESTORE\.txt/)).toBeTruthy();
  });

  it('触发主控升级保留字符串 runId 并在状态变化后展示安全回滚结果', async () => {
    let statusCalls = 0;
    vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
      if (url === '/panel/api/server/getPanelUpdateInfo') {
        return {
          success: true,
          msg: '',
          obj: {
            channel: 'stable',
            currentVersion: '2.0.10',
            latestVersion: 'v2.1.0',
            updateAvailable: true,
          },
        };
      }
      if (url === '/panel/api/server/getUpdateStatus') {
        statusCalls += 1;
        if (statusCalls <= 1) {
          return {
            success: true,
            msg: '',
            obj: {
              runId: '',
              state: 'pending',
              exitCode: 0,
              finishedAt: 0,
            },
          };
        }
        return {
          success: true,
          msg: '',
          obj: {
            runId: '1735689600987654321',
            state: 'failed',
            exitCode: 2,
            finishedAt: 1735689650,
            phase: 'healthcheck',
            reason: '新版主控启动后健康检查未通过',
            rollbackState: 'restored',
            backupPath: '/var/backups/xmb/upgrade-rollback-1',
            recoveryHint: '已安全恢复旧版程序并验证运行',
            targetVersion: 'v2.1.0',
          },
        };
      }
      return { success: true, msg: '', obj: null };
    });

    const postSpy = vi.spyOn(HttpUtil, 'post').mockResolvedValue({
      success: true,
      msg: '已启动更新',
      obj: { runId: '1735689600987654321' },
    });

    renderWithProviders(<PanelUpdateCard />);

    await waitFor(() => {
      expect(screen.getByText('立即升级主控')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: '立即升级主控' }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('/panel/api/server/updatePanel');
      expect(screen.getByText('已安全回滚旧版')).toBeTruthy();
      expect(screen.getByText('阶段：执行有界健康检查')).toBeTruthy();
      expect(screen.getByText(/runId: 1735689600987654321/)).toBeTruthy();
    });
  });
});
