import { useCallback, useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  getValedit,
  previewValedit,
  valeditBroadcastURL,
} from '../api';
import { openSSEStream } from '../api/sse';
import type { ValeditEditFields, ValeditEntry } from '../api/types';
import {
  broadcastEditValidator,
  connectWallet,
  detectWallets,
  type WalletKind,
} from '../lib/wallet';
import Spinner from './Spinner';

type Mode = 'wallet' | 'ssh';
type Phase = 'form' | 'preview' | 'running' | 'done' | 'error';

interface Props {
  entry: ValeditEntry;
  onClose: () => void;
  onDone?: () => void;
}

export default function ValEditModal({ entry, onClose, onDone }: Props) {
  const [mode, setMode] = useState<Mode>('wallet');
  const [phase, setPhase] = useState<Phase>('form');
  const [err, setErr] = useState('');
  const [log, setLog] = useState<string[]>([]);
  const [previewOut, setPreviewOut] = useState('');
  const [txHash, setTxHash] = useState('');
  const [walletAddr, setWalletAddr] = useState('');
  const [walletKind, setWalletKind] = useState<WalletKind>('keplr');
  const cancelRef = useRef<(() => void) | null>(null);
  const bottomRef = useRef<HTMLDivElement>(null);

  const oc = entry.on_chain;
  const [moniker, setMoniker] = useState(oc?.moniker ?? '');
  const [identity, setIdentity] = useState(oc?.identity ?? '');
  const [website, setWebsite] = useState(oc?.website ?? '');
  const [contact, setContact] = useState(oc?.security_contact ?? '');
  const [details, setDetails] = useState(oc?.details ?? '');
  const [commission, setCommission] = useState('');
  const [fees, setFees] = useState(entry.fee_denom ? `5000${entry.fee_denom}` : '');
  const [gasPrices, setGasPrices] = useState(entry.gas_price ?? '');
  const [keyringBackend, setKeyringBackend] = useState('file');
  const [keyringPass, setKeyringPass] = useState('');
  const [restOverride, setRestOverride] = useState(entry.rest_url || '');
  const [restDebounced, setRestDebounced] = useState(restOverride);
  useEffect(() => {
    const t = setTimeout(() => setRestDebounced(restOverride.trim()), 400);
    return () => clearTimeout(t);
  }, [restOverride]);

  const wallets = detectWallets();

  const detailQ = useQuery({
    queryKey: ['valedit', entry.name, restDebounced],
    queryFn: () => getValedit(entry.name, restDebounced || undefined),
  });

  useEffect(() => {
    const h = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && phase !== 'running') onClose();
    };
    window.addEventListener('keydown', h);
    return () => window.removeEventListener('keydown', h);
  }, [onClose, phase]);

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [log, previewOut]);

  useEffect(() => () => { cancelRef.current?.(); }, []);

  // Hydrate form when detail loads
  useEffect(() => {
    const m = detailQ.data?.validator.on_chain;
    if (!m) return;
    setMoniker((v) => v || m.moniker || '');
    setIdentity((v) => v || m.identity || '');
    setWebsite((v) => v || m.website || '');
    setContact((v) => v || m.security_contact || '');
    setDetails((v) => v || m.details || '');
  }, [detailQ.data]);

  const buildFields = useCallback((): ValeditEditFields => {
    const f: ValeditEditFields = {};
    const base = detailQ.data?.validator.on_chain;
    if (moniker && moniker !== (base?.moniker ?? oc?.moniker ?? '')) f.moniker = moniker;
    if (identity && identity !== (base?.identity ?? oc?.identity ?? '')) f.identity = identity;
    if (website && website !== (base?.website ?? oc?.website ?? '')) f.website = website;
    if (contact && contact !== (base?.security_contact ?? oc?.security_contact ?? '')) {
      f.security_contact = contact;
    }
    if (details && details !== (base?.details ?? oc?.details ?? '')) f.details = details;
    if (commission.trim()) f.commission_rate = commission.trim();
    if (fees.trim()) f.fees = fees.trim();
    if (gasPrices.trim()) f.gas_prices = gasPrices.trim();
    if (mode === 'ssh') {
      f.keyring_backend = keyringBackend;
      if (keyringPass) f.keyring_password = keyringPass;
    }
    return f;
  }, [
    moniker, identity, website, contact, details, commission, fees, gasPrices,
    mode, keyringBackend, keyringPass, detailQ.data, oc,
  ]);

  const handleWalletConnect = async () => {
    setErr('');
    try {
      const w = detailQ.data?.wallet;
      if (!w?.chain_id) throw new Error('wallet chain params missing — set rest_url/rpc in service config');
      const { address } = await connectWallet(walletKind, w);
      setWalletAddr(address);
      setLog((p) => [...p, `connected ${walletKind}: ${address}`]);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleWalletBroadcast = async () => {
    setErr('');
    setPhase('running');
    setLog([]);
    try {
      const w = detailQ.data?.wallet;
      const v = detailQ.data?.validator ?? entry;
      if (!w?.chain_id) throw new Error('missing wallet params');
      const fields = buildFields();
      if (!Object.keys(fields).some((k) => !['fees', 'gas_prices', 'keyring_backend', 'keyring_password', 'confirm'].includes(k))) {
        throw new Error('change at least one validator field');
      }
      const { address, signer } = await connectWallet(walletKind, w);
      setWalletAddr(address);
      setLog((p) => [...p, `signing MsgEditValidator as ${address}…`]);
      const rpc = w.rpc || v.rpc_url;
      const denom = w.fee_denom || v.fee_denom || 'uatom';
      const gp = (w.gas_price || '0.025').replace(new RegExp(denom + '$'), '') || '0.025';
      const { transactionHash } = await broadcastEditValidator(
        rpc,
        signer,
        address,
        v.valoper || w.valoper,
        {
          moniker: fields.moniker,
          identity: fields.identity,
          website: fields.website,
          securityContact: fields.security_contact,
          details: fields.details,
          commissionRate: fields.commission_rate,
        },
        denom,
        gp,
      );
      setTxHash(transactionHash);
      setLog((p) => [...p, `tx: ${transactionHash}`]);
      setPhase('done');
      onDone?.();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
      setPhase('error');
    }
  };

  const handleSSHPreview = async () => {
    setErr('');
    setPhase('preview');
    try {
      const fields = buildFields();
      const res = await previewValedit(entry.name, fields);
      setPreviewOut(res.output || res.error || JSON.stringify(res));
      if (!res.ok) setErr(res.error || 'preview failed');
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
      setPhase('error');
    }
  };

  const handleSSHBroadcast = () => {
    setErr('');
    setPhase('running');
    setLog([]);
    const fields = { ...buildFields(), confirm: true };
    cancelRef.current = openSSEStream(
      valeditBroadcastURL(entry.name),
      'POST',
      (msg) => {
        try {
          const ev = JSON.parse(msg.data) as { step: string; msg: string };
          setLog((p) => [...p, `[${ev.step}] ${ev.msg}`]);
          if (ev.step === 'error') setPhase('error');
          if (ev.step === 'complete') {
            setPhase('done');
            onDone?.();
          }
        } catch {
          setLog((p) => [...p, msg.data]);
        }
      },
      () => { setPhase((ph) => (ph === 'running' ? 'done' : ph)); onDone?.(); },
      (e) => { setErr(e.message); setPhase('error'); },
      fields,
    );
  };

  const inputStyle: React.CSSProperties = {
    width: '100%',
    padding: '0.4rem 0.55rem',
    borderRadius: 6,
    border: '1px solid var(--vn-border)',
    background: 'var(--vn-bg)',
    color: 'var(--vn-text)',
    fontSize: '0.8rem',
  };
  const labelStyle: React.CSSProperties = {
    display: 'block',
    fontSize: '0.7rem',
    color: 'var(--vn-text-muted)',
    marginBottom: 4,
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center p-4"
      style={{ backgroundColor: 'rgba(0,0,0,0.6)', backdropFilter: 'blur(3px)' }}
      role="dialog"
      aria-modal="true"
      aria-label={`Edit validator ${entry.name}`}
      onClick={(e) => { if (e.target === e.currentTarget && phase !== 'running') onClose(); }}
    >
      <div
        className="w-full max-w-xl rounded-xl overflow-hidden flex flex-col"
        style={{
          backgroundColor: 'var(--vn-surface)',
          border: '1px solid var(--vn-border)',
          boxShadow: 'var(--vn-shadow-md)',
          maxHeight: '92vh',
        }}
      >
        <div className="flex items-center justify-between px-5 py-4 flex-shrink-0" style={{ borderBottom: '1px solid var(--vn-border)' }}>
          <div>
            <h2 className="text-sm font-semibold" style={{ color: 'var(--vn-text)' }}>vAleditor</h2>
            <p className="text-xs font-mono mt-0.5" style={{ color: 'var(--vn-primary)' }}>
              {entry.name} · {entry.chain_id || entry.chain_name}
            </p>
            {entry.valoper && (
              <p className="text-[0.65rem] font-mono mt-0.5 truncate max-w-md" style={{ color: 'var(--vn-text-muted)' }}>
                {entry.valoper}
              </p>
            )}
          </div>
          {phase !== 'running' && (
            <button onClick={onClose} className="p-1.5 rounded-md cursor-pointer" style={{ color: 'var(--vn-text-muted)' }} aria-label="Close">✕</button>
          )}
        </div>

        <div className="px-5 py-3 flex gap-2 flex-shrink-0" style={{ borderBottom: '1px solid var(--vn-border)' }}>
          {(['wallet', 'ssh'] as Mode[]).map((m) => (
            <button
              key={m}
              type="button"
              disabled={phase === 'running'}
              onClick={() => { setMode(m); setPhase('form'); setErr(''); }}
              className="px-3 py-1 rounded-md text-xs font-medium cursor-pointer"
              style={{
                background: mode === m ? 'var(--vn-primary)' : 'transparent',
                color: mode === m ? '#fff' : 'var(--vn-text-muted)',
                border: '1px solid var(--vn-border)',
              }}
            >
              {m === 'wallet' ? 'Keplr / Rabby' : 'SSH keyring'}
            </button>
          ))}
        </div>

        <div className="px-5 py-4 overflow-y-auto space-y-3 flex-1">
          {detailQ.isLoading && <Spinner label="Loading on-chain…" />}

          {(oc?.commission_rate || oc?.min_self_delegation || detailQ.data?.validator.on_chain) && (
            <p className="text-xs" style={{ color: 'var(--vn-text-muted)' }}>
              {(() => {
                const m = detailQ.data?.validator.on_chain ?? oc;
                if (!m) return null;
                return (
                  <>
                    {m.commission_rate && (
                      <>
                        Commission: <code style={{ color: 'var(--vn-primary)' }}>{m.commission_rate}</code>
                        {m.commission_max_rate ? ` (max ${m.commission_max_rate}, Δ ${m.commission_max_change_rate}/day)` : ''}
                      </>
                    )}
                    {m.min_self_delegation ? (
                      <> · Min self-delegation (read-only): <code style={{ color: 'var(--vn-text)' }}>{m.min_self_delegation}</code></>
                    ) : null}
                    {m.jailed ? ' · JAILED' : ''}
                  </>
                );
              })()}
            </p>
          )}

          <label style={labelStyle}>REST URL (on-chain read)
            <input style={inputStyle} value={restOverride} onChange={(e) => setRestOverride(e.target.value)} placeholder="https://api.example.com" />
          </label>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label style={labelStyle}>Moniker
              <input style={inputStyle} value={moniker} onChange={(e) => setMoniker(e.target.value)} maxLength={70} />
            </label>
            <label style={labelStyle}>Identity (keybase)
              <input style={inputStyle} value={identity} onChange={(e) => setIdentity(e.target.value)} />
            </label>
            <label style={labelStyle}>Website
              <input style={inputStyle} value={website} onChange={(e) => setWebsite(e.target.value)} />
            </label>
            <label style={labelStyle}>Security contact
              <input style={inputStyle} value={contact} onChange={(e) => setContact(e.target.value)} />
            </label>
          </div>
          <label style={labelStyle}>Details
            <textarea style={{ ...inputStyle, minHeight: 64 }} value={details} onChange={(e) => setDetails(e.target.value)} maxLength={2000} />
          </label>
          <label style={labelStyle}>New commission rate (0–1 decimal, empty = no change)
            <input style={inputStyle} value={commission} onChange={(e) => setCommission(e.target.value)} placeholder="0.05" />
          </label>

          {mode === 'wallet' && (
            <div className="space-y-2">
              <div className="flex gap-2 items-center flex-wrap">
                <select
                  style={{ ...inputStyle, width: 'auto' }}
                  value={walletKind}
                  onChange={(e) => setWalletKind(e.target.value as WalletKind)}
                >
                  <option value="keplr">Keplr {wallets.keplr ? '✓' : '(not detected)'}</option>
                  <option value="rabby">Rabby {wallets.rabby ? '✓' : '(not detected)'}</option>
                </select>
                <button type="button" className="px-3 py-1.5 rounded-md text-xs cursor-pointer" style={{ border: '1px solid var(--vn-border)', color: 'var(--vn-text)' }} onClick={handleWalletConnect}>
                  Connect
                </button>
                {walletAddr && <span className="text-[0.65rem] font-mono" style={{ color: 'var(--vn-success)' }}>{walletAddr}</span>}
              </div>
              <p className="text-[0.65rem]" style={{ color: 'var(--vn-text-muted)' }}>
                Operator key must be in the wallet. Set <code>rpc_url</code>, <code>rest_url</code>, <code>fee_denom</code> on the mirrored service config.
              </p>
            </div>
          )}

          {mode === 'ssh' && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <label style={labelStyle}>Fees (e.g. 5000ncheq)
                <input style={inputStyle} value={fees} onChange={(e) => setFees(e.target.value)} />
              </label>
              <label style={labelStyle}>Gas prices (alt to fees)
                <input style={inputStyle} value={gasPrices} onChange={(e) => setGasPrices(e.target.value)} />
              </label>
              <label style={labelStyle}>Keyring backend
                <select style={inputStyle} value={keyringBackend} onChange={(e) => setKeyringBackend(e.target.value)}>
                  <option value="file">file (recommended)</option>
                  <option value="test">test</option>
                  <option value="os">os (may hang over SSH)</option>
                </select>
              </label>
              <label style={labelStyle}>Keyring password (optional)
                <input style={inputStyle} type="password" value={keyringPass} onChange={(e) => setKeyringPass(e.target.value)} autoComplete="off" />
              </label>
              <p className="text-[0.65rem] sm:col-span-2" style={{ color: 'var(--vn-text-muted)' }}>
                SSH runs <code>edit_validator.sh</code> on <strong>{entry.vm_name}</strong> as key <code>{entry.wallet_key_name || entry.name}</code>.
              </p>
            </div>
          )}

          {err && (
            <div className="text-xs rounded-md px-3 py-2" style={{ background: 'color-mix(in srgb, var(--vn-danger) 15%, transparent)', color: 'var(--vn-danger)' }}>
              {err}
            </div>
          )}

          {(previewOut || log.length > 0) && (
            <pre
              className="text-[0.65rem] font-mono p-3 rounded-md overflow-auto max-h-48"
              style={{ background: 'var(--vn-bg)', border: '1px solid var(--vn-border)', color: 'var(--vn-text)' }}
            >
              {previewOut}
              {log.join('\n')}
              <div ref={bottomRef} />
            </pre>
          )}

          {txHash && (
            <p className="text-xs" style={{ color: 'var(--vn-success)' }}>
              Tx: <code>{txHash}</code>
              {entry.explorer && (
                <> · <a href={`${entry.explorer.replace(/\/$/, '')}/tx/${txHash}`} target="_blank" rel="noreferrer">explorer</a></>
              )}
            </p>
          )}

          {phase === 'running' && <Spinner label={mode === 'wallet' ? 'Signing / broadcasting…' : 'SSH broadcast…'} />}
        </div>

        <div className="px-5 py-3 flex gap-2 justify-end flex-shrink-0" style={{ borderTop: '1px solid var(--vn-border)' }}>
          {phase !== 'running' && (
            <button type="button" onClick={onClose} className="px-3 py-1.5 rounded-md text-xs cursor-pointer" style={{ color: 'var(--vn-text-muted)' }}>
              Close
            </button>
          )}
          {mode === 'ssh' && phase !== 'running' && (
            <button type="button" onClick={handleSSHPreview} className="px-3 py-1.5 rounded-md text-xs cursor-pointer" style={{ border: '1px solid var(--vn-border)', color: 'var(--vn-text)' }}>
              Preview (dry-run)
            </button>
          )}
          {mode === 'ssh' && (phase === 'preview' || phase === 'form' || phase === 'done' || phase === 'error') && (
            <button type="button" onClick={handleSSHBroadcast} className="px-3 py-1.5 rounded-md text-xs font-medium cursor-pointer" style={{ background: 'var(--vn-primary)', color: '#fff' }}>
              Confirm broadcast
            </button>
          )}
          {mode === 'wallet' && phase !== 'running' && (
            <button type="button" onClick={handleWalletBroadcast} className="px-3 py-1.5 rounded-md text-xs font-medium cursor-pointer" style={{ background: 'var(--vn-primary)', color: '#fff' }}>
              Sign &amp; broadcast
            </button>
          )}
        </div>
      </div>
    </div>
  );
}
