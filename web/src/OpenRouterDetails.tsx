import { useEffect, useState } from "react";
import { api } from "./api";

type Usage = {
  usage_source?: string;
  generation_id?: string;
  cost_usd?: string | null;
  settlement?: string;
  normalized_usage?: Record<string, unknown>;
  cache?: { cache_status?: string; cache_source_id?: string };
};

export function OpenRouterUsage({ requestID, running }: { requestID: string; running: boolean }) {
  const [usage, setUsage] = useState<Usage | null>(null);
  useEffect(() => {
    let active = true;
    setUsage(null);
    const load = () => api<Usage>(`/api/admin/requests/${encodeURIComponent(requestID)}/usage`).then((value) => {
      if (active && value.usage_source === "openrouter_reported") setUsage(value);
    }).catch(() => {});
    void load();
    const timer = running ? setInterval(() => void load(), 5000) : undefined;
    return () => { active = false; if (timer) clearInterval(timer); };
  }, [requestID, running]);
  if (!usage) return null;
  const counts = usage.normalized_usage ?? {};
  return <section aria-label="OpenRouter usage">
    <h3>Provider usage</h3>
    <dl className="mdl-facts">
      <div><dt>Actual cost (USD)</dt><dd>{usage.cost_usd ?? "Not reported"} · {usage.settlement}</dd></div>
      <div><dt>Response cache</dt><dd>{usage.cache?.cache_status || "Not reported"}</dd></div>
      {Object.entries(counts).filter(([key, value]) => key !== "source" && value !== null && value !== undefined).map(([key, value]) =>
        <div key={key}><dt>{key.replaceAll("_", " ")}</dt><dd>{typeof value === "object" ? JSON.stringify(value) : String(value)}</dd></div>
      )}
      {usage.generation_id && <div><dt>Generation</dt><dd>{usage.generation_id}</dd></div>}
    </dl>
  </section>;
}

export function OpenRouterModelDetails({ modelID }: { modelID: string }) {
  const [metadata, setMetadata] = useState<Record<string, unknown> | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let active = true;
    setMetadata(null); setError("");
    void api<Record<string, unknown>>(`/api/admin/models/${encodeURIComponent(modelID)}/openrouter`).then((value) => {
      if (active) setMetadata(value);
    }).catch(() => { if (active) setError("Provider capabilities could not be loaded. Refresh to try again."); });
    return () => { active = false; };
  }, [modelID]);
  return <details>
    <summary>OpenRouter options, voices, limits and pricing</summary>
    {error ? <p role="status">{error}</p> : metadata ? <>
      <p>{metadata.stale ? "Last successful catalog; refresh is pending." : "Provider catalog. Model and endpoint restrictions apply."}</p>
      <pre style={{ maxHeight: 400, overflow: "auto", whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{JSON.stringify(metadata, null, 2)}</pre>
    </> : <p role="status">Loading provider capabilities…</p>}
  </details>;
}
