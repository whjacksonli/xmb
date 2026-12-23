import { useEffect, useMemo, useState } from 'react';
import { Sparkles } from 'lucide-react';
import { SideDrawer } from '@/components/ui/drawer';
import { Button } from '@/components/ui/button';
import { Input, Textarea } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/select';
import { JsonEditor } from '@/components/xmb/JsonEditor';
import { createDefaultOutboundSettings } from '@/lib/xray/outbound-defaults';
import {
  buildFlatSocksSettings,
  inspectSocksOutboundSettings,
} from '@/lib/xray/socks-outbound';
import { RandomUtil, Wireguard } from '@/utils';
import { getMessage } from '@/utils/messageBus';

export type RawOutboundRecord = Record<string, unknown> & {
  tag: string;
  protocol: string;
  settings?: Record<string, unknown>;
  streamSettings?: Record<string, unknown>;
  mux?: Record<string, unknown>;
};

const OUTBOUND_PROTOCOLS = [
  { value: 'socks', label: 'SOCKS5 代理' },
  { value: 'http', label: 'HTTP 代理' },
  { value: 'wireguard', label: 'WireGuard / WARP' },
  { value: 'vless', label: 'VLESS' },
  { value: 'trojan', label: 'Trojan' },
  { value: 'shadowsocks', label: 'Shadowsocks' },
  { value: 'vmess', label: 'VMess' },
  { value: 'freedom', label: 'Freedom (直连)' },
] as const;

const SS_CIPHERS = [
  '2022-blake3-aes-128-gcm',
  '2022-blake3-aes-256-gcm',
  '2022-blake3-chacha20-poly1305',
  'aes-256-gcm',
  'chacha20-ietf-poly1305',
] as const;

export interface NodeOutboundDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editingOutbound: RawOutboundRecord | null;
  existingTags: string[];
  onSave: (outbound: RawOutboundRecord, prevTag: string | null) => void;
}

export function NodeOutboundDrawer({
  open,
  onOpenChange,
  editingOutbound,
  existingTags,
  onSave,
}: NodeOutboundDrawerProps) {
  const isEdit = editingOutbound != null;
  const isProtectedTag =
    editingOutbound?.tag === 'direct' || editingOutbound?.tag === 'blocked';
  const complexSocksReason = useMemo(() => {
    if (!editingOutbound || editingOutbound.protocol !== 'socks') return null;
    const inspection = inspectSocksOutboundSettings(editingOutbound.settings);
    return inspection.kind === 'legacy_complex' ? inspection.message : null;
  }, [editingOutbound]);

  const [mode, setMode] = useState<'form' | 'json'>('form');
  const [tag, setTag] = useState('');
  const [protocol, setProtocol] = useState('socks');

  const [address, setAddress] = useState('');
  const [port, setPort] = useState('1080');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [uuid, setUuid] = useState('');
  const [ssMethod, setSsMethod] = useState<string>('2022-blake3-aes-128-gcm');
  const [vlessFlow, setVlessFlow] = useState('');
  const [security, setSecurity] = useState('none');
  const [sni, setSni] = useState('');

  const [wgSecretKey, setWgSecretKey] = useState('');
  const [wgAddress, setWgAddress] = useState('172.16.0.2/32');
  const [wgPeerPublicKey, setWgPeerPublicKey] = useState('');
  const [wgEndpoint, setWgEndpoint] = useState('engage.cloudflareclient.com:2408');
  const [wgMtu, setWgMtu] = useState('1420');
  const [wgReserved, setWgReserved] = useState('');

  const [freedomDomainStrategy, setFreedomDomainStrategy] = useState('AsIs');
  const [jsonText, setJsonText] = useState('');

  useEffect(() => {
    if (!open) return;
    setMode('form');
    if (editingOutbound) {
      setTag(editingOutbound.tag || '');
      const proto = editingOutbound.protocol || 'socks';
      setProtocol(proto);
      setJsonText(JSON.stringify(editingOutbound, null, 2));

      const st = (editingOutbound.settings || {}) as Record<string, unknown>;
      const stream = (editingOutbound.streamSettings || {}) as Record<string, unknown>;
      setSecurity(typeof stream.security === 'string' ? stream.security : 'none');
      const tls = (stream.tlsSettings || {}) as Record<string, unknown>;
      setSni(typeof tls.serverName === 'string' ? tls.serverName : '');

      if (proto === 'socks') {
        const inspection = inspectSocksOutboundSettings(st);
        if (inspection.kind === 'legacy_complex') {
          setMode('json');
          setAddress(inspection.firstAddress);
          setPort(String(inspection.firstPort ?? 1080));
          setUsername('');
          setPassword('');
        } else {
          setAddress(inspection.fields.address);
          setPort(String(inspection.fields.port));
          setUsername(inspection.fields.user);
          setPassword(inspection.fields.pass);
        }
      } else if (proto === 'http') {
        const servers = Array.isArray(st.servers)
          ? (st.servers as Array<Record<string, unknown>>)
          : [];
        const srv = servers[0] || {};
        setAddress(typeof srv.address === 'string' ? srv.address : '');
        setPort(String(srv.port || 8080));
        const users = Array.isArray(srv.users)
          ? (srv.users as Array<Record<string, unknown>>)
          : [];
        setUsername(typeof users[0]?.user === 'string' ? users[0].user : '');
        setPassword(typeof users[0]?.pass === 'string' ? users[0].pass : '');
      } else if (proto === 'shadowsocks') {
        const servers = Array.isArray(st.servers)
          ? (st.servers as Array<Record<string, unknown>>)
          : [];
        const srv = servers[0] || {};
        setAddress(typeof srv.address === 'string' ? srv.address : '');
        setPort(String(srv.port || 8388));
        setSsMethod(typeof srv.method === 'string' ? srv.method : '2022-blake3-aes-128-gcm');
        setPassword(typeof srv.password === 'string' ? srv.password : '');
      } else if (proto === 'trojan') {
        const servers = Array.isArray(st.servers)
          ? (st.servers as Array<Record<string, unknown>>)
          : [];
        const srv = servers[0] || {};
        setAddress(typeof srv.address === 'string' ? srv.address : '');
        setPort(String(srv.port || 443));
        setPassword(typeof srv.password === 'string' ? srv.password : '');
      } else if (proto === 'vless') {
        const vnext = Array.isArray(st.vnext)
          ? (st.vnext as Array<Record<string, unknown>>)
          : [];
        if (vnext.length > 0) {
          const vn = vnext[0] || {};
          setAddress(typeof vn.address === 'string' ? vn.address : '');
          setPort(String(vn.port || 443));
          const users = Array.isArray(vn.users)
            ? (vn.users as Array<Record<string, unknown>>)
            : [];
          setUuid(typeof users[0]?.id === 'string' ? users[0].id : '');
          setVlessFlow(typeof users[0]?.flow === 'string' ? users[0].flow : '');
        } else {
          setAddress(typeof st.address === 'string' ? st.address : '');
          setPort(String(st.port || 443));
          setUuid(typeof st.id === 'string' ? st.id : '');
          setVlessFlow(typeof st.flow === 'string' ? st.flow : '');
        }
      } else if (proto === 'vmess') {
        const vnext = Array.isArray(st.vnext)
          ? (st.vnext as Array<Record<string, unknown>>)
          : [];
        const vn = vnext[0] || {};
        setAddress(typeof vn.address === 'string' ? vn.address : '');
        setPort(String(vn.port || 443));
        const users = Array.isArray(vn.users)
          ? (vn.users as Array<Record<string, unknown>>)
          : [];
        setUuid(typeof users[0]?.id === 'string' ? users[0].id : '');
      } else if (proto === 'wireguard') {
        setWgSecretKey(typeof st.secretKey === 'string' ? st.secretKey : '');
        setWgAddress(
          Array.isArray(st.address) ? st.address.join(', ') : '172.16.0.2/32',
        );
        setWgMtu(String(st.mtu || 1420));
        setWgReserved(Array.isArray(st.reserved) ? st.reserved.join(', ') : '');
        const peers = Array.isArray(st.peers)
          ? (st.peers as Array<Record<string, unknown>>)
          : [];
        setWgPeerPublicKey(typeof peers[0]?.publicKey === 'string' ? peers[0].publicKey : '');
        setWgEndpoint(typeof peers[0]?.endpoint === 'string' ? peers[0].endpoint : '');
      } else if (proto === 'freedom') {
        setFreedomDomainStrategy(
          typeof st.domainStrategy === 'string' ? st.domainStrategy : 'AsIs',
        );
      }
    } else {
      const nextTag = `socks-${RandomUtil.randomLowerAndNum(4)}`;
      setTag(nextTag);
      setProtocol('socks');
      setAddress('');
      setPort('1080');
      setUsername('');
      setPassword('');
      setUuid('');
      setSsMethod('2022-blake3-aes-128-gcm');
      setVlessFlow('');
      setSecurity('none');
      setSni('');
      const kp = Wireguard.generateKeypair();
      setWgSecretKey(kp.privateKey);
      setWgAddress('172.16.0.2/32');
      setWgPeerPublicKey('');
      setWgEndpoint('engage.cloudflareclient.com:2408');
      setWgMtu('1420');
      setWgReserved('');
      setFreedomDomainStrategy('AsIs');
      setJsonText(
        JSON.stringify(
          {
            tag: nextTag,
            protocol: 'socks',
            settings: createDefaultOutboundSettings('socks'),
          },
          null,
          2,
        ),
      );
    }
  }, [open, editingOutbound]);

  const buildFromForm = (): RawOutboundRecord | null => {
    const cleanTag = tag.trim();
    if (!cleanTag) {
      getMessage().error('请填写出站标识 Tag');
      return null;
    }
    if (cleanTag === 'api') {
      getMessage().error('Tag 不能使用系统保留字 api');
      return null;
    }
    const prevTag = editingOutbound?.tag ?? null;
    if (cleanTag !== prevTag && existingTags.includes(cleanTag)) {
      getMessage().error(`出站标识「${cleanTag}」已存在`);
      return null;
    }

    const base: RawOutboundRecord = {
      ...(editingOutbound ? { ...editingOutbound } : {}),
      tag: cleanTag,
      protocol,
    };

    if (protocol === 'blackhole') {
      base.settings = base.settings || {};
      return base;
    }

    if (protocol === 'freedom') {
      base.settings = {
        ...(base.settings || {}),
        domainStrategy: freedomDomainStrategy || 'AsIs',
      };
      return base;
    }

    if (protocol === 'wireguard') {
      if (!wgSecretKey.trim() || !wgPeerPublicKey.trim() || !wgEndpoint.trim()) {
        getMessage().error('WireGuard 需要填写本端私钥、对端公钥与 Endpoint');
        return null;
      }
      const addrs = wgAddress
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      const reservedNums = wgReserved
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
        .map((s) => Number(s))
        .filter((n) => Number.isFinite(n));
      const settings: Record<string, unknown> = {
        secretKey: wgSecretKey.trim(),
        address: addrs.length > 0 ? addrs : ['172.16.0.2/32'],
        mtu: Number(wgMtu) || 1420,
        noKernelTun: true,
        peers: [
          {
            publicKey: wgPeerPublicKey.trim(),
            endpoint: wgEndpoint.trim(),
            allowedIPs: ['0.0.0.0/0', '::/0'],
          },
        ],
      };
      if (reservedNums.length === 3) {
        settings.reserved = reservedNums;
      }
      base.settings = settings;
      return base;
    }

    const cleanAddr = address.trim();
    const portNum = Math.trunc(Number(port) || 0);
    if (!cleanAddr || portNum < 1 || portNum > 65535) {
      getMessage().error('请填写有效的远端服务器地址与端口（1–65535）');
      return null;
    }

    if (protocol === 'socks') {
      const prevSettings =
        editingOutbound?.protocol === 'socks' ? editingOutbound.settings : undefined;
      const inspection = inspectSocksOutboundSettings(prevSettings);
      if (inspection.kind === 'legacy_complex') {
        getMessage().error(`出站「${cleanTag}」${inspection.message}`);
        return null;
      }
      base.settings = buildFlatSocksSettings(
        {
          address: cleanAddr,
          port: portNum,
          user: username,
          pass: password,
        },
        inspection.preservedSettings,
      );
    } else if (protocol === 'http') {
      const serverObj: Record<string, unknown> = {
        address: cleanAddr,
        port: portNum,
      };
      if (username.trim() || password.trim()) {
        serverObj.users = [{ user: username.trim(), pass: password.trim() }];
      }
      base.settings = {
        ...(editingOutbound?.protocol === 'http' ? editingOutbound.settings : {}),
        servers: [serverObj],
      };
    } else if (protocol === 'shadowsocks') {
      if (!password.trim()) {
        getMessage().error('请填写 Shadowsocks 密码');
        return null;
      }
      base.settings = {
        servers: [
          {
            address: cleanAddr,
            port: portNum,
            method: ssMethod,
            password: password.trim(),
          },
        ],
      };
    } else if (protocol === 'trojan') {
      if (!password.trim()) {
        getMessage().error('请填写 Trojan 密码');
        return null;
      }
      base.settings = {
        servers: [
          {
            address: cleanAddr,
            port: portNum,
            password: password.trim(),
          },
        ],
      };
    } else if (protocol === 'vless') {
      if (!uuid.trim()) {
        getMessage().error('请填写 VLESS UUID');
        return null;
      }
      base.settings = {
        vnext: [
          {
            address: cleanAddr,
            port: portNum,
            users: [
              {
                id: uuid.trim(),
                encryption: 'none',
                ...(vlessFlow.trim() ? { flow: vlessFlow.trim() } : {}),
              },
            ],
          },
        ],
      };
    } else if (protocol === 'vmess') {
      if (!uuid.trim()) {
        getMessage().error('请填写 VMess UUID');
        return null;
      }
      base.settings = {
        vnext: [
          {
            address: cleanAddr,
            port: portNum,
            users: [{ id: uuid.trim(), security: 'auto' }],
          },
        ],
      };
    }

    if (protocol === 'vless' || protocol === 'trojan' || protocol === 'vmess') {
      const prevStream = (base.streamSettings || {}) as Record<string, unknown>;
      const nextStream: Record<string, unknown> = {
        ...prevStream,
        network: typeof prevStream.network === 'string' ? prevStream.network : 'tcp',
        security,
      };
      if (security === 'tls') {
        nextStream.tlsSettings = {
          ...((prevStream.tlsSettings || {}) as Record<string, unknown>),
          serverName: sni.trim() || cleanAddr,
        };
      }
      base.streamSettings = nextStream;
    }

    return base;
  };

  const handleConfirm = () => {
    const prevTag = editingOutbound?.tag ?? null;
    if (mode === 'json') {
      try {
        const parsed = JSON.parse(jsonText) as RawOutboundRecord;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          getMessage().error('出站配置必须是 JSON 对象');
          return;
        }
        const cleanTag = typeof parsed.tag === 'string' ? parsed.tag.trim() : '';
        const cleanProto = typeof parsed.protocol === 'string' ? parsed.protocol.trim() : '';
        if (!cleanTag || !cleanProto) {
          getMessage().error('JSON 中必须包含有效的 tag 与 protocol');
          return;
        }
        if (cleanTag !== prevTag && existingTags.includes(cleanTag)) {
          getMessage().error(`出站标识「${cleanTag}」已存在`);
          return;
        }
        parsed.tag = cleanTag;
        parsed.protocol = cleanProto;
        onSave(parsed, prevTag);
        onOpenChange(false);
      } catch (err) {
        getMessage().error(`JSON 语法错误: ${err instanceof Error ? err.message : String(err)}`);
      }
      return;
    }

    const built = buildFromForm();
    if (!built) return;
    onSave(built, prevTag);
    onOpenChange(false);
  };

  const switchToMode = (next: 'form' | 'json') => {
    if (next === 'form' && mode === 'json') {
      if (complexSocksReason) {
        getMessage().error(
          `出站「${editingOutbound?.tag || tag || 'socks'}」${complexSocksReason}`,
        );
        return;
      }
      try {
        const parsed = JSON.parse(jsonText) as RawOutboundRecord;
        if (
          parsed &&
          typeof parsed === 'object' &&
          !Array.isArray(parsed) &&
          parsed.protocol === 'socks'
        ) {
          const inspection = inspectSocksOutboundSettings(parsed.settings);
          if (inspection.kind === 'legacy_complex') {
            const label =
              (typeof parsed.tag === 'string' && parsed.tag.trim()) || tag || 'socks';
            getMessage().error(`出站「${label}」${inspection.message}`);
            return;
          }
        }
      } catch {
        getMessage().error('JSON 语法错误，请先修正后再切换回表单模式');
        return;
      }
    }
    if (next === 'json' && mode === 'form') {
      const preview = buildFromForm();
      if (preview) {
        setJsonText(JSON.stringify(preview, null, 2));
      }
    }
    setMode(next);
  };

  return (
    <SideDrawer
      open={open}
      onOpenChange={onOpenChange}
      title={isEdit ? `编辑出站 · ${editingOutbound?.tag}` : '新建节点出站'}
      description="配置此节点专用的上游代理出口（如 SOCKS5 住宅代理、WARP 或链式落地），保存后可在右侧分流规则中引用。"
      widthClassName="max-w-xl"
      footer={
        <>
          <Button variant="secondary" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button onClick={handleConfirm}>{isEdit ? '更新出站' : '添加出站'}</Button>
        </>
      }
    >
      <div className="space-y-4">
        <div className="flex items-center justify-between border-b border-[color:var(--xmb-border-subtle)] pb-2.5">
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => switchToMode('form')}
              className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                mode === 'form'
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'bg-[color:var(--xmb-card-inner)] text-[color:var(--xmb-text-muted)]'
              }`}
            >
              表单模式
            </button>
            <button
              type="button"
              onClick={() => switchToMode('json')}
              className={`rounded-full px-3 py-1 text-xs font-medium cursor-pointer ${
                mode === 'json'
                  ? 'bg-[color:var(--xmb-inbound)] text-white'
                  : 'bg-[color:var(--xmb-card-inner)] text-[color:var(--xmb-text-muted)]'
              }`}
            >
              JSON 源码
            </button>
          </div>
          {isProtectedTag ? (
            <span className="text-xs text-[color:var(--xmb-text-muted)]">系统保底出站标识不可改名</span>
          ) : null}
        </div>

        {complexSocksReason ? (
          <div
            role="alert"
            className="rounded-[10px] border border-[color:var(--xmb-warn)]/40 bg-[color:var(--xmb-warn)]/10 px-3 py-2 text-xs text-[color:var(--xmb-text)]"
          >
            当前 SOCKS5 出站{complexSocksReason}。
          </div>
        ) : null}

        {mode === 'json' ? (
          <div className="space-y-2">
            <p className="text-xs text-[color:var(--xmb-text-muted)]">
              可直接编辑完整 Xray Outbound 对象（包含 streamSettings、mux、proxySettings 等高级字段）。
            </p>
            <JsonEditor value={jsonText} onChange={setJsonText} minHeight="340px" />
          </div>
        ) : (
          <div className="space-y-4">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  出站标识 Tag *
                </span>
                <Input
                  value={tag}
                  disabled={isProtectedTag}
                  onChange={(e) => setTag(e.target.value)}
                  placeholder="例如 socks-ai"
                  className="font-mono"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
                  出站协议
                </span>
                <NativeSelect
                  value={protocol}
                  disabled={isProtectedTag}
                  onChange={(e) => {
                    const nextProto = e.target.value;
                    setProtocol(nextProto);
                    if (!isEdit && tag.startsWith('socks-')) {
                      setTag(`${nextProto}-${RandomUtil.randomLowerAndNum(4)}`);
                    }
                    if (nextProto === 'socks') setPort('1080');
                    else if (nextProto === 'http') setPort('8080');
                    else if (nextProto === 'shadowsocks') setPort('8388');
                    else if (nextProto === 'vless' || nextProto === 'trojan' || nextProto === 'vmess') {
                      setPort('443');
                    }
                  }}
                >
                  {OUTBOUND_PROTOCOLS.map((p) => (
                    <option key={p.value} value={p.value}>
                      {p.label}
                    </option>
                  ))}
                  {protocol === 'blackhole' ? <option value="blackhole">Blackhole (阻断)</option> : null}
                </NativeSelect>
              </label>
            </div>

            {(protocol === 'socks' || protocol === 'http') ? (
              <div className="xmb-inner space-y-3 p-3.5">
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <label className="block space-y-1 sm:col-span-2">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">服务器地址 *</span>
                    <Input
                      value={address}
                      onChange={(e) => setAddress(e.target.value)}
                      placeholder="例如 198.51.100.20 或 proxy.example.com"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">端口 *</span>
                    <Input
                      type="number"
                      min={1}
                      max={65535}
                      value={port}
                      onChange={(e) => setPort(e.target.value)}
                      className="tabular-nums"
                    />
                  </label>
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      认证用户名（可选）
                    </span>
                    <Input
                      value={username}
                      onChange={(e) => setUsername(e.target.value)}
                      placeholder="无认证可留空"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      认证密码（可选）
                    </span>
                    <Input
                      type="password"
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      placeholder="无认证可留空"
                    />
                  </label>
                </div>
              </div>
            ) : null}

            {protocol === 'shadowsocks' ? (
              <div className="xmb-inner space-y-3 p-3.5">
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <label className="block space-y-1 sm:col-span-2">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">服务器地址 *</span>
                    <Input value={address} onChange={(e) => setAddress(e.target.value)} />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">端口 *</span>
                    <Input
                      type="number"
                      value={port}
                      onChange={(e) => setPort(e.target.value)}
                      className="tabular-nums"
                    />
                  </label>
                </div>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">加密算法</span>
                    <NativeSelect value={ssMethod} onChange={(e) => setSsMethod(e.target.value)}>
                      {SS_CIPHERS.map((c) => (
                        <option key={c} value={c}>
                          {c}
                        </option>
                      ))}
                    </NativeSelect>
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">连接密码 *</span>
                    <Input
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      className="font-mono text-xs"
                    />
                  </label>
                </div>
              </div>
            ) : null}

            {(protocol === 'vless' || protocol === 'trojan' || protocol === 'vmess') ? (
              <div className="xmb-inner space-y-3 p-3.5">
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <label className="block space-y-1 sm:col-span-2">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">服务器地址 *</span>
                    <Input value={address} onChange={(e) => setAddress(e.target.value)} />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">端口 *</span>
                    <Input
                      type="number"
                      value={port}
                      onChange={(e) => setPort(e.target.value)}
                      className="tabular-nums"
                    />
                  </label>
                </div>

                {protocol === 'trojan' ? (
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">Trojan 密码 *</span>
                    <Input
                      value={password}
                      onChange={(e) => setPassword(e.target.value)}
                      className="font-mono text-xs"
                    />
                  </label>
                ) : (
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <label className="block space-y-1">
                      <span className="text-xs text-[color:var(--xmb-text-muted)]">用户 UUID *</span>
                      <Input
                        value={uuid}
                        onChange={(e) => setUuid(e.target.value)}
                        className="font-mono text-xs"
                      />
                    </label>
                    {protocol === 'vless' ? (
                      <label className="block space-y-1">
                        <span className="text-xs text-[color:var(--xmb-text-muted)]">
                          Flow（可选）
                        </span>
                        <Input
                          value={vlessFlow}
                          onChange={(e) => setVlessFlow(e.target.value)}
                          placeholder="xtls-rprx-vision"
                        />
                      </label>
                    ) : null}
                  </div>
                )}

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">传输安全</span>
                    <NativeSelect value={security} onChange={(e) => setSecurity(e.target.value)}>
                      <option value="none">无加密 (none)</option>
                      <option value="tls">TLS</option>
                    </NativeSelect>
                  </label>
                  {security === 'tls' ? (
                    <label className="block space-y-1">
                      <span className="text-xs text-[color:var(--xmb-text-muted)]">TLS SNI</span>
                      <Input
                        value={sni}
                        onChange={(e) => setSni(e.target.value)}
                        placeholder={address || 'example.com'}
                      />
                    </label>
                  ) : null}
                </div>
              </div>
            ) : null}

            {protocol === 'wireguard' ? (
              <div className="xmb-inner space-y-3 p-3.5">
                <div className="flex items-center justify-between">
                  <span className="text-xs font-semibold text-[color:var(--xmb-text)]">
                    WireGuard / Cloudflare WARP 参数
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="secondary"
                    onClick={() => setWgSecretKey(Wireguard.generateKeypair().privateKey)}
                  >
                    <Sparkles className="h-3.5 w-3.5" />
                    随机生成私钥
                  </Button>
                </div>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    本端私钥 SecretKey *
                  </span>
                  <Input
                    value={wgSecretKey}
                    onChange={(e) => setWgSecretKey(e.target.value)}
                    className="font-mono text-xs"
                  />
                </label>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      隧道内网地址（逗号分隔）
                    </span>
                    <Input
                      value={wgAddress}
                      onChange={(e) => setWgAddress(e.target.value)}
                      placeholder="172.16.0.2/32, 2606:4700:.../128"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">Endpoint *</span>
                    <Input
                      value={wgEndpoint}
                      onChange={(e) => setWgEndpoint(e.target.value)}
                      placeholder="engage.cloudflareclient.com:2408"
                    />
                  </label>
                </div>
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    对端公钥 Peer PublicKey *
                  </span>
                  <Input
                    value={wgPeerPublicKey}
                    onChange={(e) => setWgPeerPublicKey(e.target.value)}
                    placeholder="bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
                    className="font-mono text-xs"
                  />
                </label>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">MTU</span>
                    <Input
                      type="number"
                      value={wgMtu}
                      onChange={(e) => setWgMtu(e.target.value)}
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-xs text-[color:var(--xmb-text-muted)]">
                      WARP Reserved（可选，3 个整数）
                    </span>
                    <Input
                      value={wgReserved}
                      onChange={(e) => setWgReserved(e.target.value)}
                      placeholder="例如 12, 34, 56"
                    />
                  </label>
                </div>
              </div>
            ) : null}

            {protocol === 'freedom' ? (
              <div className="xmb-inner p-3.5">
                <label className="block space-y-1">
                  <span className="text-xs text-[color:var(--xmb-text-muted)]">
                    直连域名解析策略 domainStrategy
                  </span>
                  <NativeSelect
                    value={freedomDomainStrategy}
                    onChange={(e) => setFreedomDomainStrategy(e.target.value)}
                  >
                    <option value="AsIs">AsIs（系统默认）</option>
                    <option value="UseIP">UseIP（双栈）</option>
                    <option value="UseIPv4">UseIPv4（优先 IPv4）</option>
                    <option value="UseIPv6">UseIPv6（优先 IPv6）</option>
                  </NativeSelect>
                </label>
              </div>
            ) : null}
          </div>
        )}
      </div>
    </SideDrawer>
  );
}

export interface OutboundLinkImportModalProps {
  value: string;
  onChange: (v: string) => void;
}

export function OutboundLinkTextarea({ value, onChange }: OutboundLinkImportModalProps) {
  return (
    <label className="block space-y-1.5">
      <span className="text-xs font-medium text-[color:var(--xmb-text-muted)]">
        粘贴分享链接（支持 vless://、vmess://、trojan://、ss://、hy2://、wireguard://）
      </span>
      <Textarea
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder="vless://..."
        className="font-mono text-xs"
      />
    </label>
  );
}
