import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { renderWithProviders } from './test-utils';
import { queryClient } from '@/queryClient';
import { HttpUtil } from '@/utils';
import {
  PANEL_UPDATE_MAX_CONSECUTIVE_ERRORS,
  PANEL_UPDATE_MAX_MISMATCH_POLLS,
  PANEL_UPDATE_MAX_POLL_DURATION_MS,
  PANEL_UPDATE_POLL_INTERVAL_MS,
  PANEL_UPDATE_STALE_PENDING_SECS,
  PanelUpdateCard,
} from '@/features/settings/PanelUpdateCard';

describe('主控在线升级与状态回退展示', () => {
  beforeEach(() => {
    queryClient.clear();
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.useRealTimers();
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

  it('过期 pending 状态不会锁死升级按钮，提供提示并允许重新查询', async () => {
    const staleTimestamp = Math.floor(Date.now() / 1000) - PANEL_UPDATE_STALE_PENDING_SECS - 120;
    const getSpy = vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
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
            runId: '1735689600111111111',
            state: 'pending',
            exitCode: 0,
            finishedAt: 0,
            phase: 'starting',
            updatedAt: staleTimestamp,
          },
        };
      }
      return { success: true, msg: '', obj: null };
    });

    renderWithProviders(<PanelUpdateCard />);

    await waitFor(() => {
      expect(screen.getByText(/检测到上次升级状态已过期/)).toBeTruthy();
    });

    expect(screen.getByRole('button', { name: '立即升级主控' }).hasAttribute('disabled')).toBe(
      false,
    );
    const prevCalls = getSpy.mock.calls.length;
    fireEvent.click(screen.getByRole('button', { name: '重新查询状态' }));
    await waitFor(() => {
      expect(getSpy.mock.calls.length).toBeGreaterThan(prevCalls);
    });
  });

  it('连续状态不可用或 runId 持续不一致时有界停止轮询并恢复可重试', async () => {
    vi.useFakeTimers();
    let mode: 'idle' | 'mismatch' | 'unavailable' = 'idle';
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
        if (mode === 'idle') {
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
        if (mode === 'unavailable') {
          return { success: false, msg: '503', obj: null };
        }
        return {
          success: true,
          msg: '',
          obj: {
            runId: '1735689600999999999',
            state: 'pending',
            exitCode: 0,
            finishedAt: 0,
            phase: 'download',
            updatedAt: Math.floor(Date.now() / 1000),
          },
        };
      }
      return { success: true, msg: '', obj: null };
    });
    vi.spyOn(HttpUtil, 'post').mockResolvedValue({
      success: true,
      msg: 'ok',
      obj: { runId: '1735689600123456789' },
    });

    renderWithProviders(<PanelUpdateCard />);
    await act(async () => {
      await Promise.resolve();
    });

    mode = 'mismatch';
    fireEvent.click(screen.getByRole('button', { name: '立即升级主控' }));
    await act(async () => {
      await Promise.resolve();
    });

    for (let i = 0; i < PANEL_UPDATE_MAX_MISMATCH_POLLS; i += 1) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(PANEL_UPDATE_POLL_INTERVAL_MS);
      });
    }

    expect(screen.getByText(/与本次任务（1735689600123456789）不一致/)).toBeTruthy();
    expect(screen.getByRole('button', { name: '立即升级主控' }).hasAttribute('disabled')).toBe(
      false,
    );

    mode = 'unavailable';
    fireEvent.click(screen.getByRole('button', { name: '立即升级主控' }));
    await act(async () => {
      await Promise.resolve();
    });
    for (let i = 0; i < PANEL_UPDATE_MAX_CONSECUTIVE_ERRORS; i += 1) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(PANEL_UPDATE_POLL_INTERVAL_MS);
      });
    }

    expect(screen.getByText(/连续多次无法获取升级状态/)).toBeTruthy();
    expect(screen.getByRole('button', { name: '立即升级主控' }).hasAttribute('disabled')).toBe(
      false,
    );
  });

  it('持续 pending 卡死超过上限时间后自动停止轮询', async () => {
    vi.useFakeTimers();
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
      return {
        success: true,
        msg: '',
        obj: {
          runId: '1735689600555555555',
          state: 'pending',
          exitCode: 0,
          finishedAt: 0,
          phase: 'download',
          updatedAt: Math.floor(Date.now() / 1000),
        },
      };
    });

    renderWithProviders(<PanelUpdateCard />);
    await act(async () => {
      await Promise.resolve();
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(
        PANEL_UPDATE_MAX_POLL_DURATION_MS + PANEL_UPDATE_POLL_INTERVAL_MS,
      );
    });

    expect(screen.getByText(/升级状态轮询已超过 5 分钟仍未结束/)).toBeTruthy();
    expect(screen.getByRole('button', { name: '立即升级主控' }).hasAttribute('disabled')).toBe(
      false,
    );
  });
});
