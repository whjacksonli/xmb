import { useCallback, useEffect, useState } from 'react';
import { useForm } from 'react-hook-form';
import { KeyRound, Lock, Moon, ShieldCheck, Sun, User } from 'lucide-react';
import { HttpUtil } from '@/utils';
import { getPanelBasePathPrefix } from '@/lib/runtime-globals';
import { useTheme } from '@/app/theme';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { ToastViewport } from '@/components/ui/toast';
import { LoginFormSchema, TwoFactorCodeSchema, type LoginFormValues } from '@/schemas/login';
import { getMessage } from '@/utils/messageBus';

export default function LoginPage() {
  const { isDark, toggleTheme } = useTheme();
  const [fetched, setFetched] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [twoFactorEnable, setTwoFactorEnable] = useState(false);

  const {
    register,
    handleSubmit,
    formState: { errors },
  } = useForm<LoginFormValues>({
    defaultValues: { username: '', password: '', twoFactorCode: '' },
  });

  useEffect(() => {
    let cancelled = false;
    HttpUtil.post('/getTwoFactorEnable', undefined, { silent: true })
      .then((msg) => {
        if (cancelled) return;
        if (msg.success) setTwoFactorEnable(Boolean(msg.obj));
        setFetched(true);
      })
      .catch(() => {
        if (!cancelled) setFetched(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const onSubmit = useCallback(
    async (values: LoginFormValues) => {
      const parsed = LoginFormSchema.safeParse(values);
      if (!parsed.success) {
        getMessage().error('请填写用户名和密码');
        return;
      }
      if (twoFactorEnable) {
        const tf = TwoFactorCodeSchema.safeParse(values.twoFactorCode);
        if (!tf.success) {
          getMessage().error('请输入 6 位两步验证码');
          return;
        }
      }
      setSubmitting(true);
      try {
        const msg = await HttpUtil.post('/login', values);
        if (msg.success) {
          window.location.href = `${getPanelBasePathPrefix()}/panel/`;
        }
      } finally {
        setSubmitting(false);
      }
    },
    [twoFactorEnable],
  );

  return (
    <div className="relative flex min-h-screen items-center justify-center px-4 py-12">
      <div className="fixed right-5 top-5 z-20">
        <Button
          variant="secondary"
          size="icon"
          aria-label={isDark ? '切换到浅色模式' : '切换到深色模式'}
          onClick={toggleTheme}
        >
          {isDark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
      </div>

      <div className="xmb-glass w-full max-w-md p-8">
        <div className="mb-6 flex items-center gap-3">
          <span className="inline-flex h-10 w-10 items-center justify-center rounded-2xl bg-[color:var(--xmb-inbound)] text-lg font-black text-white shadow-sm">
            ◉
          </span>
          <div>
            <h1 className="text-xl font-bold tracking-tight text-[color:var(--xmb-text)]">
              XMB 节点控制台
            </h1>
            <p className="text-xs text-[color:var(--xmb-text-muted)]">
              轻量多节点 Xray 面板 · 登录以继续
            </p>
          </div>
        </div>

        {!fetched ? (
          <div className="py-10 text-center text-sm text-[color:var(--xmb-text-muted)]">
            正在连接面板…
          </div>
        ) : (
          <form onSubmit={handleSubmit(onSubmit)} className="space-y-4">
            <label className="block space-y-1.5">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">用户名</span>
              <div className="relative">
                <User className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-[color:var(--xmb-text-muted)]" />
                <Input
                  autoComplete="username"
                  placeholder="请输入管理员用户名"
                  className="pl-9"
                  {...register('username', { required: true })}
                />
              </div>
              {errors.username ? (
                <span className="text-xs text-[color:var(--xmb-danger)]">请输入用户名</span>
              ) : null}
            </label>

            <label className="block space-y-1.5">
              <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">密码</span>
              <div className="relative">
                <Lock className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-[color:var(--xmb-text-muted)]" />
                <Input
                  type="password"
                  autoComplete="current-password"
                  placeholder="请输入密码"
                  className="pl-9"
                  {...register('password', { required: true })}
                />
              </div>
              {errors.password ? (
                <span className="text-xs text-[color:var(--xmb-danger)]">请输入密码</span>
              ) : null}
            </label>

            {twoFactorEnable ? (
              <label className="block space-y-1.5">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  两步验证码（TOTP）
                </span>
                <div className="relative">
                  <KeyRound className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-[color:var(--xmb-text-muted)]" />
                  <Input
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    placeholder="6 位动态验证码"
                    maxLength={6}
                    className="pl-9 tabular-nums tracking-widest"
                    {...register('twoFactorCode')}
                  />
                </div>
              </label>
            ) : null}

            <Button type="submit" size="lg" disabled={submitting} className="mt-2 w-full">
              <ShieldCheck className="h-4 w-4" />
              {submitting ? '正在验证…' : '登录面板'}
            </Button>
          </form>
        )}
      </div>

      <ToastViewport />
    </div>
  );
}
