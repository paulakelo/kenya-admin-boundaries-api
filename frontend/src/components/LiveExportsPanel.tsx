import { useCallback, useEffect, useMemo, useState } from "react";
import axios from "axios";
import { createRealtimeClient, type SealedLiveQuery } from "@neon/realtime/client";
import { RealtimeProvider, useLiveQuery } from "@neon/realtime-react";
import { CloudUpload, Download, Radio, Trash2, X } from "lucide-react";

const API_BASE = import.meta.env.VITE_API_BASE_URL || "/api/v1";

interface BoundaryExportRow {
  id: string | number;
  scope: string;
  object_key: string;
  content_type: string;
  size_bytes: string | number;
  created_at: Date | string;
}

interface SealResponse {
  sealedQuery: SealedLiveQuery<BoundaryExportRow>;
  realtimeUrl: string;
}

interface LiveExportsInnerProps {
  sealedQuery: SealedLiveQuery<BoundaryExportRow>;
  refreshQuery: () => Promise<SealedLiveQuery<BoundaryExportRow>>;
  selectedScope: string;
  onClose: () => void;
}

function formatBytes(val: string | number): string {
  const num = typeof val === "string" ? Number(val) : val;
  if (!Number.isFinite(num)) return String(val);
  if (num < 1024) return `${num} B`;
  if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
  return `${(num / (1024 * 1024)).toFixed(2)} MB`;
}

function LiveExportsInner({
  sealedQuery,
  refreshQuery,
  selectedScope,
  onClose,
}: LiveExportsInnerProps) {
  const { data, status, error, utils } = useLiveQuery(sealedQuery, { refreshQuery });
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  const handleSnapshot = async () => {
    setBusy(true);
    setActionError(null);
    try {
      const res = await axios.post<{ txid?: string }>(`${API_BASE}/exports`, {
        scope: selectedScope,
      });
      if (res.data?.txid) {
        await utils.awaitTxId(res.data.txid, 10_000);
      }
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to create export");
    } finally {
      setBusy(false);
    }
  };

  const handleDownload = async (id: string | number) => {
    setActionError(null);
    try {
      const res = await axios.get<{ download_url: string }>(`${API_BASE}/exports/${id}/url`);
      if (res.data?.download_url) {
        window.open(res.data.download_url, "_blank", "noopener,noreferrer");
      }
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to presign export URL");
    }
  };

  const handleDelete = async (id: string | number) => {
    setActionError(null);
    try {
      await axios.delete(`${API_BASE}/exports/${id}`);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to delete export");
    }
  };

  const statusColor =
    status === "live"
      ? "text-emerald-400"
      : status === "error"
      ? "text-red-400"
      : "text-amber-400";

  return (
    <aside
      aria-label="Neon Live GeoJSON Exports"
      className="w-80 bg-surface-raised border border-border-strong rounded-lg p-4 shadow-2xl flex flex-col gap-3 max-h-[70vh]"
    >
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Radio className={`h-4 w-4 ${statusColor}`} aria-hidden="true" />
          <div>
            <h2 className="text-xs font-bold uppercase tracking-wider text-text-heading">
              Neon Live Exports
            </h2>
            <span className={`text-[11px] font-mono ${statusColor}`}>
              Realtime: {status}
            </span>
          </div>
        </div>
        <button
          type="button"
          onClick={onClose}
          aria-label="Close Neon Live Exports"
          className="text-text-muted hover:text-text-heading p-1 rounded cursor-pointer"
        >
          <X className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      </div>

      <button
        type="button"
        disabled={busy}
        onClick={handleSnapshot}
        className="w-full py-2 px-3 rounded-md bg-accent text-surface-base font-bold text-xs flex items-center justify-center gap-1.5 hover:opacity-90 disabled:opacity-50 cursor-pointer"
      >
        <CloudUpload className="h-3.5 w-3.5" aria-hidden="true" />
        <span>{busy ? "Uploading to Neon S3..." : `Snapshot (${selectedScope})`}</span>
      </button>

      {(actionError || status === "error") && (
        <p role="alert" className="text-xs text-red-400 break-words">
          {actionError || error?.message || "Realtime subscription error"}
        </p>
      )}

      <div className="overflow-y-auto flex-1 space-y-2 pr-1">
        {data === undefined ? (
          <p className="text-xs text-text-muted">Connecting to Neon Realtime...</p>
        ) : data.length === 0 ? (
          <p className="text-xs text-text-muted">
            No GeoJSON snapshots yet. Click Snapshot above to store one in Neon Object Storage.
          </p>
        ) : (
          data.map((row) => (
            <div
              key={String(row.id)}
              className="p-2.5 rounded-md bg-surface-base border border-border-strong flex items-center justify-between gap-2"
            >
              <div className="min-w-0">
                <div className="text-xs font-semibold text-text-heading truncate">
                  {row.scope}
                </div>
                <div className="text-[11px] font-mono text-text-muted truncate">
                  {formatBytes(row.size_bytes)}
                </div>
              </div>
              <div className="flex items-center gap-1 shrink-0">
                <button
                  type="button"
                  onClick={() => handleDownload(row.id)}
                  title="Download via presigned Neon Object Storage URL"
                  aria-label={`Download ${row.scope}`}
                  className="p-1.5 rounded hover:bg-surface-overlay text-text-heading cursor-pointer"
                >
                  <Download className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
                <button
                  type="button"
                  onClick={() => handleDelete(row.id)}
                  title="Delete snapshot"
                  aria-label={`Delete ${row.scope}`}
                  className="p-1.5 rounded hover:bg-surface-overlay text-text-muted hover:text-red-400 cursor-pointer"
                >
                  <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              </div>
            </div>
          ))
        )}
      </div>
    </aside>
  );
}

interface LiveExportsPanelProps {
  selectedScope: string;
  onClose: () => void;
}

export default function LiveExportsPanel({ selectedScope, onClose }: LiveExportsPanelProps) {
  const [sealed, setSealed] = useState<SealResponse | null>(null);
  const [initError, setInitError] = useState<string | null>(null);

  const fetchSealed = useCallback(async (): Promise<SealResponse> => {
    const res = await axios.post<SealResponse>(`${API_BASE}/realtime/exports`);
    return res.data;
  }, []);

  useEffect(() => {
    let cancelled = false;
    fetchSealed()
      .then((data) => {
        if (!cancelled) setSealed(data);
      })
      .catch((err) => {
        if (!cancelled) {
          setInitError(err instanceof Error ? err.message : "Realtime unavailable");
        }
      });
    return () => {
      cancelled = true;
    };
  }, [fetchSealed]);

  const realtimeUrl = sealed?.realtimeUrl || import.meta.env.VITE_NEON_REALTIME_URL || "";

  const client = useMemo(() => {
    if (!realtimeUrl) return null;
    return createRealtimeClient({ url: realtimeUrl });
  }, [realtimeUrl]);

  useEffect(() => {
    return () => {
      client?.close();
    };
  }, [client]);

  const refreshQuery = useCallback(async () => {
    const res = await fetchSealed();
    return res.sealedQuery;
  }, [fetchSealed]);

  if (initError) {
    return (
      <aside className="w-80 bg-surface-raised border border-border-strong rounded-lg p-4 shadow-2xl">
        <div className="flex items-center justify-between mb-2">
          <span className="text-xs font-bold text-text-heading">Neon Live Exports</span>
          <button type="button" onClick={onClose} className="text-text-muted hover:text-text-heading p-1 cursor-pointer">
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
        <p className="text-xs text-red-400">{initError}</p>
      </aside>
    );
  }

  if (!sealed || !client) {
    return (
      <aside className="w-80 bg-surface-raised border border-border-strong rounded-lg p-4 shadow-2xl">
        <p className="text-xs text-text-muted">Initializing Neon Realtime session...</p>
      </aside>
    );
  }

  return (
    <RealtimeProvider client={client}>
      <LiveExportsInner
        sealedQuery={sealed.sealedQuery}
        refreshQuery={refreshQuery}
        selectedScope={selectedScope}
        onClose={onClose}
      />
    </RealtimeProvider>
  );
}
