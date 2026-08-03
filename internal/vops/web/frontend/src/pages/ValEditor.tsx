import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { getValeditList, syncValedit } from '../api';
import type { ValeditEntry } from '../api/types';
import ValEditModal from '../components/ValEditModal';
import Badge from '../components/Badge';
import Spinner from '../components/Spinner';

export default function ValEditorPage() {
  const qc = useQueryClient();
  const [selected, setSelected] = useState<ValeditEntry | null>(null);
  const [syncMsg, setSyncMsg] = useState('');
  const [syncing, setSyncing] = useState(false);

  const { data, isLoading, error, refetch, isFetching } = useQuery({
    queryKey: ['valedit-list'],
    queryFn: () => getValeditList(true),
    refetchInterval: 60_000,
  });

  const validators = data?.validators ?? [];

  const handleSync = async () => {
    setSyncing(true);
    setSyncMsg('');
    try {
      const res = await syncValedit();
      setSyncMsg(`Synced ${res.synced} validator(s) → services`);
      await qc.invalidateQueries({ queryKey: ['valedit-list'] });
    } catch (e) {
      setSyncMsg(e instanceof Error ? e.message : 'sync failed');
    } finally {
      setSyncing(false);
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold" style={{ color: 'var(--vn-text)' }}>
            vAleditor
          </h1>
          <p className="text-xs mt-1" style={{ color: 'var(--vn-text-muted)' }}>
            Edit on-chain validator metadata (moniker, commission, website, contact) via Keplr/Rabby or SSH node keyring.
            Auto-mirrors units with <code>node_type=validator</code> into the services registry.
          </p>
        </div>
        <div className="flex gap-2">
          <button
            type="button"
            onClick={() => refetch()}
            disabled={isFetching}
            className="px-3 py-1.5 rounded-md text-xs cursor-pointer"
            style={{ border: '1px solid var(--vn-border)', color: 'var(--vn-text)' }}
          >
            {isFetching ? 'Refreshing…' : 'Refresh'}
          </button>
          <button
            type="button"
            onClick={handleSync}
            disabled={syncing}
            className="px-3 py-1.5 rounded-md text-xs font-medium cursor-pointer"
            style={{ background: 'var(--vn-primary)', color: '#fff' }}
          >
            {syncing ? 'Syncing…' : 'Sync units → services'}
          </button>
        </div>
      </div>

      {syncMsg && (
        <p className="text-xs" style={{ color: 'var(--vn-text-muted)' }}>{syncMsg}</p>
      )}

      {isLoading && <Spinner label="Loading validators…" />}
      {error && (
        <div className="text-xs rounded-md px-3 py-2" style={{ color: 'var(--vn-danger)' }}>
          {(error as Error).message}
        </div>
      )}

      {!isLoading && validators.length === 0 && (
        <div
          className="rounded-lg p-6 text-center text-sm"
          style={{ border: '1px dashed var(--vn-border)', color: 'var(--vn-text-muted)' }}
        >
          No validator units found. Add a unit with <code>node_type=validator</code> on the Services page, then Sync.
        </div>
      )}

      {validators.length > 0 && (
        <div className="overflow-x-auto rounded-lg" style={{ border: '1px solid var(--vn-border)' }}>
          <table className="w-full text-left text-xs" style={{ borderCollapse: 'collapse' }}>
            <thead>
              <tr style={{ background: 'var(--vn-surface)', borderBottom: '1px solid var(--vn-border)' }}>
                {['Name', 'Chain', 'Valoper', 'Moniker', 'Commission', 'VM', ''].map((h) => (
                  <th key={h} className="px-3 py-2 font-medium" style={{ color: 'var(--vn-text-muted)' }}>{h}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {validators.map((v) => (
                <tr
                  key={v.name}
                  style={{ borderBottom: '1px solid var(--vn-border)' }}
                  className="hover:bg-[color-mix(in_srgb,var(--vn-primary)_6%,transparent)]"
                >
                  <td className="px-3 py-2 font-mono" style={{ color: 'var(--vn-text)' }}>{v.name}</td>
                  <td className="px-3 py-2">
                    <span style={{ color: 'var(--vn-text)' }}>{v.chain_name}</span>
                    <div className="text-[0.65rem] font-mono" style={{ color: 'var(--vn-text-muted)' }}>{v.chain_id}</div>
                  </td>
                  <td className="px-3 py-2 font-mono max-w-[12rem] truncate" title={v.valoper} style={{ color: 'var(--vn-text-muted)' }}>
                    {v.valoper || '—'}
                  </td>
                  <td className="px-3 py-2" style={{ color: 'var(--vn-text)' }}>
                    {v.on_chain?.moniker || (v.service_config?.moniker as string) || '—'}
                    {v.on_chain?.jailed && (
                      <span className="ml-1"><Badge status="blocked" /></span>
                    )}
                    {v.on_chain?.error && (
                      <div className="text-[0.65rem]" style={{ color: 'var(--vn-danger)' }} title={v.on_chain.error}>REST err</div>
                    )}
                  </td>
                  <td className="px-3 py-2 font-mono" style={{ color: 'var(--vn-text-muted)' }}>
                    {v.on_chain?.commission_rate
                      ? `${(parseFloat(v.on_chain.commission_rate) * 100).toFixed(2)}%`
                      : '—'}
                  </td>
                  <td className="px-3 py-2" style={{ color: 'var(--vn-text-muted)' }}>{v.vm_name || '—'}</td>
                  <td className="px-3 py-2 text-right">
                    <button
                      type="button"
                      onClick={() => setSelected(v)}
                      className="px-2.5 py-1 rounded-md text-xs font-medium cursor-pointer"
                      style={{ background: 'var(--vn-primary)', color: '#fff' }}
                    >
                      Edit
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {selected && (
        <ValEditModal
          entry={selected}
          onClose={() => setSelected(null)}
          onDone={() => { qc.invalidateQueries({ queryKey: ['valedit-list'] }); }}
        />
      )}
    </div>
  );
}
