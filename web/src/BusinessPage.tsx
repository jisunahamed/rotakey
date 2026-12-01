import { useCallback, useEffect, useRef, useState } from "react";
import { Building2, Check, ChevronRight, Copy, KeyRound, Plus, RefreshCw, Settings2 } from "lucide-react";
import { Button, SectionHeader } from "./ui";
import "./business.css";
import { api } from "./api";
import { errorMessage } from "./lib/format";

type Business = {
  id: string;
  name: string;
  workspace_id: string;
  verified_at?: string | null;
  has_token: boolean;
  workspace_writes: boolean;
  max_running: number;
  user_count: number;
  active_user_count: number;
  observed_cost_usd: string | null;
  base_path: string;
};

type User = {
  user_id: string;
  external_user_id: string;
  key_hash: string | null;
  status: string | null;
  byok_configured?: boolean;
  limit: string | null;
};

type Audit = {
  id: number;
  action: string;
  subject: string;
  status: number;
  created_at: string;
  details?: { revision?: string; model_count?: number; public_id?: string; public_name?: string };
};
type Usage = { request_count: number; pending_count: number; cost_usd: string | null };
type CatalogStatus = {
  revision: string;
  model_count: number;
  checked_at: string;
  changed_at: string;
  next_check_at?: string;
  refresh_interval_hours?: number;
  stale: boolean;
  last_refresh_failed: boolean;
  changes: { added: string[]; removed: string[]; updated: string[] };
  provider_details_count: number;
  details_checked_at?: string;
  details_failures: number;
  detail_source_failures?: string[];
};

const businessModelsAPI = "/api/admin/businesses/catalog-models";
const modelFields = [
  ["pricing", "Raw OpenRouter catalog pricing"], ["supported_parameters", "Supported parameters"],
  ["per_request_limits", "Request limits"], ["supported_voices", "Voices"],
  ["endpoints", "OpenRouter API paths"], ["provider_details", "Provider endpoints"],
  ["image_catalog", "Image catalog"], ["speech_catalog", "Speech catalog"],
  ["specialized_catalogs", "Video, image and other dedicated API records"],
  ["upstream_metadata", "Full OpenRouter record"],
] as const;
type BusinessModel = Partial<Record<typeof modelFields[number][0], unknown>> & {
  id: string;
  name: string;
  description?: string;
  upstream_id?: string;
  upstream_name?: string;
  model_type?: string;
  context_length?: number | null;
  max_output_tokens?: number | null;
  input_modalities?: string[] | null;
  output_modalities?: string[] | null;
  tool_calling?: boolean | null;
  vision_input?: boolean | null;
  inference_endpoints?: string[] | null;
  pricing_details?: {
    source: string;
    status: string;
    rates: { billable: string; unit: string; cost_usd: string; provider?: string; terms?: Record<string, unknown> }[];
  };
};

function BusinessModels({ baseURL, copy }: { baseURL: string; copy: (text: string, label: string) => Promise<void> }) {
  const [catalog, setCatalog] = useState<CatalogStatus & { data: BusinessModel[]; provider_id_overlaps?: string[] }>();
  const [query, setQuery] = useState("");
  const [modality, setModality] = useState("");
  const [page, setPage] = useState(0);
  const [selectedModel, setSelectedModel] = useState("");
  const [publicID, setPublicID] = useState("");
  const [publicName, setPublicName] = useState("");
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const modelDetails = useRef<HTMLElement>(null);
  const load = useCallback(async () => {
    setBusy(true);
    setError("");
    try {
      setCatalog(await api<CatalogStatus & { data: BusinessModel[]; provider_id_overlaps?: string[] }>(businessModelsAPI));
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(false);
    }
  }, []);
  useEffect(() => { void load(); }, [load]);
  const all = catalog?.data ?? [];
  const modalities = [...new Set(all.flatMap((model) => model.output_modalities ?? []))].sort();
  const needle = query.trim().toLowerCase();
  const filtered = all.filter((model) => (!modality || model.output_modalities?.includes(modality))
    && [model.id, model.name, model.upstream_id, model.upstream_name].some((value) => value?.toLowerCase().includes(needle)));
  const pageSize = 25;
  const currentPage = Math.min(page, Math.max(0, Math.ceil(filtered.length / pageSize) - 1));
  const model = all.find((item) => (item.upstream_id ?? item.id) === selectedModel);
  const pricing = model?.pricing_details;
  const pricingSources: Record<string, string> = {
    image_endpoints: "Image API", video_catalog: "Video API", model_catalog: "model catalog",
    rerank_catalog: "rerank catalog", embeddings_catalog: "embeddings catalog",
    decisions_catalog: "decisions catalog", provider_endpoints: "provider endpoints",
  };
  const providerOverlap = model && catalog?.provider_id_overlaps?.includes(model.id);
  useEffect(() => {
    if (selectedModel) modelDetails.current?.focus();
  }, [selectedModel]);
  const flag = (value?: boolean | null) => value == null ? "Unknown" : value ? "Yes" : "No";

  return <div className="biz-content">
    <section className="biz-block">
      <div className="biz-row"><div><h3>Models</h3><p>Public OpenRouter discovery catalog shared with Business integrations.</p></div>
        <Button variant="quiet" disabled={busy} onClick={() => void load()}><RefreshCw size={15} /> Reload snapshot</Button></div>
      {error && <p className="biz-error" role="alert">{error}</p>}
      {!catalog && busy && <p role="status">Loading model catalog…</p>}
      {catalog && <>
        <BusinessMetrics items={[
          ["Models", catalog.model_count.toLocaleString()],
          ["Provider details saved", `${catalog.provider_details_count ?? 0} / ${catalog.model_count}`],
          ["Catalog checked", new Date(catalog.checked_at).toLocaleString()],
          ["Provider details checked", catalog.details_checked_at ? new Date(catalog.details_checked_at).toLocaleString() : "Pending"],
        ]} />
        {catalog.stale && <p role="status">Showing the last saved catalog. The current OpenRouter refresh is due or failed.</p>}
        {!!catalog.details_failures && <p role="status">{catalog.details_failures} provider detail requests failed in the latest check. Previous details are shown where available.</p>}
        {!!catalog.detail_source_failures?.length && <p role="status">Could not refresh {catalog.detail_source_failures.join(", ")}.</p>}
        <div className="biz-row"><code className="biz-revision">{catalog.revision}</code>
          <a href={businessModelsAPI + "?revision=" + encodeURIComponent(catalog.revision)} target="_blank" rel="noreferrer">Open saved JSON</a></div>
        <div className="biz-form biz-model-filters">
          <label><span>Search models</span><input type="search" value={query} onChange={(event) => { setQuery(event.target.value); setPage(0); }} /></label>
          <label><span>Output modality</span><select value={modality} onChange={(event) => { setModality(event.target.value); setPage(0); }}>
            <option value="">All modalities</option>{modalities.map((value) => <option key={value}>{value}</option>)}
          </select></label>
        </div>
        {filtered.length > 0 ? <div className="biz-table" tabIndex={0} aria-label="Business model catalog"><table>
          <thead><tr><th scope="col">Published model</th><th scope="col">Output</th><th scope="col">Context</th><th scope="col">Provider details</th></tr></thead>
          <tbody>{filtered.slice(currentPage * pageSize, (currentPage + 1) * pageSize).map((item) => <tr key={item.id}>
            <th scope="row"><Button type="button" variant="quiet" aria-pressed={selectedModel === (item.upstream_id ?? item.id)} onClick={() => {
              setSelectedModel(item.upstream_id ?? item.id);
              setPublicID(item.id);
              setPublicName(item.name);
              setSaved(false);
              setError("");
            }}>{item.name}</Button><code>{item.id}</code>
              {catalog.provider_id_overlaps?.includes(item.id) && <small>Also used in Providers</small>}
            </th>
            <td>{item.output_modalities?.join(", ") || "Unknown"}</td><td>{item.context_length?.toLocaleString() ?? "Unknown"}</td>
            <td>{item.provider_details ? "Saved" : "Unavailable"}</td>
          </tr>)}</tbody>
        </table></div> : <p className="biz-empty">No models match your filters.</p>}
        {filtered.length > pageSize && <div className="biz-row"><span>Page {currentPage + 1} of {Math.ceil(filtered.length / pageSize)}</span>
          <div className="biz-actions"><Button variant="quiet" disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>Previous</Button>
            <Button variant="quiet" disabled={(currentPage + 1) * pageSize >= filtered.length} onClick={() => setPage(currentPage + 1)}>Next</Button></div></div>}
      </>}
    </section>
    {model && <section className="biz-block" ref={modelDetails} tabIndex={-1} aria-label="Selected model details">
      <div className="biz-row"><div><h3>{model.name}</h3><code>{model.id}</code></div>
        <Button variant="quiet" onClick={() => void copy(baseURL + "/v1/models/" + model.id.split("/").map(encodeURIComponent).join("/"), "Model URL")}>Copy model URL</Button></div>
      {model.description && <p>{model.description}</p>}
      <BusinessMetrics items={[
        ["Maximum output", model.max_output_tokens?.toLocaleString() ?? "Unknown"],
        ["Input modalities", model.input_modalities?.join(", ") || "Unknown"],
        ["Tool calling", flag(model.tool_calling)], ["Vision input", flag(model.vision_input)],
      ]} />
      <p>Inference endpoints {model.inference_endpoints?.join(", ") || "unavailable"}</p>
      <form className="biz-form" onSubmit={(event) => {
        event.preventDefault();
        setError("");
        setSaved(false);
        setBusy(true);
        void api("/api/admin/businesses/catalog-identity", {
          method: "PUT", json: { upstream_id: selectedModel, public_id: publicID, public_name: publicName },
        }).then(() => {
          setSaved(true);
          return load();
        }).catch((failure: unknown) => {
          setError(errorMessage(failure));
          setBusy(false);
        });
      }}>
        <div className="biz-model-form-title"><h4>Public identity</h4>
          <p>Changes apply to all Business integrations and their users. Leave fields blank to restore OpenRouter defaults.</p>
          {providerOverlap && <p>This ID is also used in Providers. Choose a distinct Business ID to make the two URLs easier to distinguish.</p>}
        </div>
        <label><span>Public model ID</span><input value={publicID} placeholder={model.upstream_id ?? model.id} maxLength={255} onChange={(event) => { setPublicID(event.target.value); setSaved(false); }} /></label>
        <label><span>Public display name</span><input value={publicName} placeholder={model.upstream_name ?? model.name} maxLength={256} onChange={(event) => { setPublicName(event.target.value); setSaved(false); }} /></label>
        <div className="biz-form-footer"><Button type="submit" disabled={busy}>Save public identity</Button></div>
        {saved && <p role="status">Public identity saved.</p>}
        {error && <p className="biz-error" role="alert">{error}</p>}
      </form>
      <div className="biz-block">
        <h4>Pricing</h4>
        {pricing && <p>OpenRouter {pricingSources[pricing.source] ?? pricing.source}</p>}
        {pricing?.status === "no_positive_rate_published" && <p>The displayed base rates are zero. Check the raw records for additional rates or conditions.</p>}
        {pricing?.rates.length ? <div className="biz-table" tabIndex={0} aria-label="Published model pricing">
          <table><thead><tr><th scope="col">Billable item</th><th scope="col">USD</th><th scope="col">Per</th><th scope="col">Provider and terms</th></tr></thead>
            <tbody>{pricing.rates.map((rate, index) => <tr key={index}>
              <th scope="row">{rate.billable.replaceAll("_", " ")}</th><td><code>{rate.cost_usd}</code></td>
              <td>{rate.unit === "unspecified" ? "Unit not published in this source" : rate.unit.replaceAll("_", " ")}</td>
              <td>{rate.provider || "—"}{rate.terms && <code>{JSON.stringify(rate.terms)}</code>}</td>
            </tr>)}</tbody>
          </table>
        </div> : <p>Pricing unavailable in this snapshot.</p>}
      </div>
      {modelFields.map(([key, label]) => <details className="biz-model-detail" key={key}>
        <summary>{label}{model[key] == null ? " · unavailable" : ""}</summary>
        {model[key] == null ? <p>OpenRouter did not return this information for the saved snapshot.</p> : <pre>{JSON.stringify(model[key], null, 2)}</pre>}
      </details>)}
    </section>}
  </div>;
}

function BusinessCatalog({ baseURL, copy }: { baseURL: string; copy: (text: string, label: string) => Promise<void> }) {
  const [status, setStatus] = useState<CatalogStatus>();
  const [message, setMessage] = useState("");
  useEffect(() => {
    let active = true;
    void api<CatalogStatus>("/api/admin/businesses/catalog-status").then((value) => {
      if (active) setStatus(value);
    }).catch((error: unknown) => {
      if (active) setMessage(errorMessage(error));
    });
    return () => { active = false; };
  }, []);
  const url = baseURL + "/v1/catalog/models";
  return <section className="biz-block">
    <div className="biz-row"><div><h3>Model catalog</h3><p>Use the business token to load model cards before provisioning a user.</p></div>
      {status && <BusinessStatus text={status.last_refresh_failed ? "Refresh failed" : status.stale ? "Update due" : "Current"} />}</div>
    <dl className="biz-endpoint"><dt>Catalog URL</dt><dd>
      <code>{url}</code><Button variant="quiet" type="button" onClick={() => void copy(url, "Catalog URL")}><Copy size={14} /> Copy</Button>
    </dd></dl>
    {status ? <>
      <BusinessMetrics items={[[ "Models", status.model_count.toLocaleString() ], [ "Last checked", new Date(status.checked_at).toLocaleString() ], [ "Last changed", new Date(status.changed_at).toLocaleString() ]]} />
      {status.next_check_at && <p>Next check around {new Date(status.next_check_at).toLocaleString()}. Checks run every {status.refresh_interval_hours ?? 6} hours.</p>}
      <p>Latest revision: {status.changes.added.length} added, {status.changes.updated.length} updated, {status.changes.removed.length} removed.</p>
    </> : <p role="status">{message || "Checking catalog status…"}</p>}
  </section>;
}

type WebhookStatus = {
  enabled: boolean;
  url?: string;
  last_status?: number | null;
  delivered_at?: string | null;
};

function CatalogWebhook({ path }: { path: string }) {
  const endpoint = path + "/catalog-webhook";
  const [saved, setSaved] = useState<WebhookStatus>();
  const [url, setURL] = useState("");
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [verified, setVerified] = useState(false);

  useEffect(() => {
    let active = true;
    void api<WebhookStatus>(endpoint).then((status) => {
      if (!active) return;
      setSaved(status);
      setURL(status.url ?? "");
    }).catch((failure: unknown) => {
      if (active) setError(errorMessage(failure));
    }).finally(() => {
      if (active) setBusy(false);
    });
    return () => { active = false; };
  }, [endpoint]);

  return <section className="biz-block">
    <div className="biz-row">
      <div><h3>Catalog webhook</h3><p>Send catalog updates to your backend.</p></div>
      {saved && <BusinessStatus text={saved.enabled ? "Configured" : "Not configured"} />}
    </div>
    <form className="biz-form" onSubmit={(event) => {
      event.preventDefault();
      const form = event.currentTarget;
      const secret = new FormData(form).get("signing-secret")?.toString() ?? "";
      setBusy(true);
      setVerified(false);
      setError("");
      void api<WebhookStatus>(endpoint, { method: "PUT", json: { url, secret } }).then((status) => {
        setSaved(status);
        setURL(status.url ?? "");
        form.reset();
        setVerified(true);
      }).catch((failure: unknown) => setError(errorMessage(failure))).finally(() => setBusy(false));
    }}>
      <label><span>Callback URL</span>
        <input type="url" value={url} onChange={(event) => {
          setURL(event.target.value);
          setVerified(false);
        }} placeholder="https://your-api.example/webhooks/rotakey/catalog" required />
      </label>
      <label><span>Signing secret</span>
        <input type="password" name="signing-secret" autoComplete="new-password" maxLength={1024} required={saved?.enabled === false} />
        <small>{saved?.enabled ? "Leave blank to keep the saved secret on the same host." : "Use the secret configured on your receiver."}</small>
      </label>
      <div className="biz-form-footer">
        <Button type="submit" disabled={busy || !url.trim()}>{busy ? "Checking…" : "Verify & Save"}</Button>
      </div>
    </form>
    {error && <p className="biz-error" role="alert">{error}</p>}
    {verified && <p role="status">Webhook verified and saved.</p>}
    {saved?.delivered_at && <p>Last delivery HTTP {saved.last_status} · {new Date(saved.delivered_at).toLocaleString()}</p>}
  </section>;
}

export function BusinessPage({ notify }: { notify: (message: string, tone?: "success" | "danger") => void }) {
  const [view, setView] = useState<BusinessView>("Connection");
  const [initial, setInitial] = useState(true);
  const [businesses, setBusinesses] = useState<Business[]>([]);
  const [selected, setSelected] = useState("");
  const [users, setUsers] = useState<User[]>([]);
  const [audit, setAudit] = useState<Audit[]>([]);
  const [usage, setUsage] = useState<Usage | null>(null);
  const [token, setToken] = useState("");
  const [name, setName] = useState("");
  const [workspace, setWorkspace] = useState("");
  const [management, setManagement] = useState("");
  const [cap, setCap] = useState(32);
  const [writes, setWrites] = useState(false);
  const [busy, setBusy] = useState(false);
  const [offset, setOffset] = useState(0);
  const [loadingDetails, setLoadingDetails] = useState(false);
  const [detailError, setDetailError] = useState("");
  const [keyUsage, setKeyUsage] = useState<{ user: string; usage?: number; daily?: number; monthly?: number } | null>(null);
  const current = businesses.find((item) => item.id === selected);
  const base = "/api/admin/businesses";
  const reload = useCallback(async () => {
    const result = await api<{ data: Business[] }>(base);
    setBusinesses(result.data);
    return result.data;
  }, []);

  useEffect(() => {
    let active = true;
    void reload().then(([first]) => {
      if (!active || !first) return;
      setSelected(first.id);
      setName(first.name);
      setWorkspace(first.workspace_id);
      setWrites(first.workspace_writes);
      setCap(first.max_running);
    }).catch((error: unknown) => {
      if (active) notify(errorMessage(error), "danger");
    }).finally(() => { if (active) setInitial(false); });
    return () => { active = false; };
  }, [reload, notify]);

  const loadDetails = useCallback(async (id: string, pageOffset: number) => {
    const path = base + "/" + encodeURIComponent(id);
    const [userList, auditList, report] = await Promise.all([
      api<{ data: User[] }>(path + "/users?limit=25&offset=" + pageOffset),
      api<{ data: Audit[] }>(path + "/audit"),
      api<Usage>(path + "/usage")
    ]);
    return { users: userList.data, audit: auditList.data, usage: report };
  }, []);

  useEffect(() => {
    let mounted = true;
    setUsers([]);
    setAudit([]);
    setUsage(null);
    setDetailError("");
    setLoadingDetails(Boolean(selected));
    if (selected) {
      void loadDetails(selected, offset).then((details) => {
        if (!mounted) return;
        setUsers(details.users);
        setAudit(details.audit);
        setUsage(details.usage);
      }).catch((error: unknown) => {
        if (mounted) setDetailError(errorMessage(error));
      }).finally(() => {
        if (mounted) setLoadingDetails(false);
      });
    }
    return () => { mounted = false; };
  }, [selected, offset, view, loadDetails]);

  const select = (business?: Business) => {
    setSelected(business?.id ?? "");
    setView(business ? "Connection" : "Settings");
    setKeyUsage(null);
    setOffset(0);
    setName(business?.name ?? "");
    setWorkspace(business?.workspace_id ?? "");
    setManagement("");
    setToken("");
    setCap(business?.max_running ?? 32);
    setWrites(business?.workspace_writes ?? false);
  };

  const perform = async (action: () => Promise<void>) => {
    setBusy(true);
    try {
      await action();
      await reload();
      if (selected) {
        const details = await loadDetails(selected, offset);
        setUsers(details.users);
        setAudit(details.audit);
        setUsage(details.usage);
      }
    } catch (error) {
      notify(errorMessage(error), "danger");
    } finally {
      setBusy(false);
    }
  };

  const copy = async (text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      notify(label + " copied.", "success");
    } catch {
      notify("Clipboard unavailable. Select and copy the value manually.", "danger");
    }
  };
  const path = current ? base + "/" + current.id : base;
  const baseURL = current ? location.origin + current.base_path : "";
  const save = () => perform(async () => {
    const json = { name, workspace_id: workspace, management_key: management, workspace_writes: writes, max_running: cap };
    if (current) {
      await api(path, { method: "PATCH", json });
      notify("Business settings saved.", "success");
    } else {
      const business = await api<{ id: string }>(path, { method: "POST", json });
      setSelected(business.id);
      setView("Connection");
      notify("Business added.", "success");
    }
    setManagement("");
  });

  return <div className="biz-page">
    <SectionHeader level={1} title="Business" meta="Manage partner workspaces and customer access"
      actions={<Button type="button" disabled={busy || initial} onClick={() => select()}><Plus size={16} /> Add business</Button>} />
    <div className="biz-workspace">
      <aside className="biz-directory" aria-label="Business directory">
        <div className="biz-directory-head"><h2>Directory</h2><span>{businesses.length}</span></div>
        {initial ? <p className="biz-directory-note" role="status">Loading businesses…</p> :
          businesses.length === 0 ? <p className="biz-directory-note">Your businesses will appear here.</p> :
            businesses.map((business) =>
              <button className="biz-directory-item" type="button" key={business.id} disabled={busy}
                aria-pressed={selected === business.id} onClick={() => select(business)}>
                <span className="biz-icon"><Building2 size={17} /></span>
                <span><strong>{business.name}</strong><small>{business.active_user_count.toLocaleString()} active users</small></span>
                <ChevronRight size={15} />
              </button>)}
      </aside>

      <section className="biz-detail" aria-label={current?.name ?? "New business"}>
        <header className="biz-detail-head">
          <span className="biz-icon"><Building2 size={22} /></span>
          <div><h2>{current?.name ?? "Connect a business"}</h2>
            <p>{current ? "OpenRouter workspace" : "Add a partner’s OpenRouter workspace to provision customer keys."}</p></div>
          {current && <BusinessStatus text={current.verified_at ? "Verified" : "Needs verification"} />}
        </header>
        {current && <nav aria-label="Business details" className="biz-tabs">
          {businessViews.map((item) => <button key={item} type="button" disabled={busy}
            aria-pressed={view === item} onClick={() => setView(item)}>{item}</button>)}
        </nav>}

        {(!current || view === "Settings") && <div className="biz-content">
          {current && <h3>Workspace settings</h3>}
          <form className="biz-form" onSubmit={(event) => { event.preventDefault(); void save(); }}>
            <label><span>Business name</span><input required maxLength={120} placeholder="Torve AI"
              value={name} onChange={(event) => setName(event.target.value)} /></label>
            <label><span>OpenRouter workspace ID</span><input required readOnly={Boolean(current)} placeholder="Paste workspace UUID"
              value={workspace} onChange={(event) => setWorkspace(event.target.value)} /></label>
            <label><span>{current ? "Replace Management Key" : "OpenRouter Management Key"}</span>
              <input type="password" required={!current} autoComplete="new-password" value={management}
                placeholder={current ? "Leave blank to keep the saved key" : "Paste workspace Management Key"}
                onChange={(event) => setManagement(event.target.value)} />
              <small>Use a workspace-scoped key with permission to create inference keys.</small>
            </label>
            <label><span>Maximum running requests</span><input type="number" required min={1} max={1000}
              value={cap} onChange={(event) => setCap(Number(event.target.value))} /></label>
            <label className="biz-checkbox"><input type="checkbox" checked={writes} onChange={(event) => setWrites(event.target.checked)} />
              <span>Allow workspace settings writes</span></label>
            <div className="biz-form-footer">
              <Button disabled={busy || initial} type="submit"><Settings2 size={15} />{current ? "Save settings" : "Create business"}</Button>
            </div>
          </form>
        </div>}

        {current && view === "Connection" && <div className="biz-content">
          <section className="biz-block">
            <div className="biz-row"><div><h3>Workspace access</h3><p>Checks Management Key access without running a model.</p></div>
              <Button variant="quiet" type="button" disabled={busy} onClick={() => void perform(async () => {
                await api(path + "/verify", { method: "POST", json: {} });
                notify("Workspace access verified.", "success");
              })}><RefreshCw size={15} /> Verify connection</Button></div>
            <dl className="biz-endpoint"><dt>Business base URL</dt><dd>
              <code>{baseURL}</code><Button variant="quiet" type="button" onClick={() => void copy(baseURL, "Base URL")}><Copy size={14} /> Copy</Button>
            </dd></dl>
          </section>
          <section className="biz-block">
            <div className="biz-row"><div><h3>Business API token</h3><p>Use this token on your backend to provision users and send requests.</p></div>
              <BusinessStatus text={current.has_token ? "Active" : "No token"} /></div>
            <div className="biz-actions">
              <Button type="button" disabled={busy} onClick={() => {
                if (current.has_token && !window.confirm("Replace this business token? Requests using the old token will stop working.")) return;
                void perform(async () => {
                  const result = await api<{ token: string }>(path + "/token", { method: "POST", json: {} });
                  setToken(result.token);
                });
              }}><KeyRound size={15} />{current.has_token ? "Rotate business token" : "Create business token"}</Button>
              {current.has_token && <Button variant="danger" type="button" disabled={busy} onClick={() => {
                if (!window.confirm("Revoke this business token? The partner backend will lose access.")) return;
                void perform(async () => { await api(path + "/token", { method: "DELETE" }); setToken(""); });
              }}>Revoke</Button>}
            </div>
            {token && <div className="biz-secret">
              <label><span>Save this token now. It is shown once.</span><input readOnly value={token} onFocus={(event) => event.target.select()} /></label>
              <div className="biz-actions"><Button variant="quiet" type="button" onClick={() => void copy(token, "Token")}><Copy size={14} /> Copy token</Button>
                <Button variant="quiet" type="button" onClick={() => setToken("")}>Hide token</Button></div>
            </div>}
          </section>
          <BusinessCatalog baseURL={baseURL} copy={copy} />
          <CatalogWebhook key={current.id} path={path} />
        </div>}

        {current && view === "Models" && <BusinessModels key={current.id} baseURL={baseURL} copy={copy} />}

        {current && (view === "Users" || view === "Usage" || view === "Activity") && <div className="biz-content">
          {detailError && <p role="alert" className="biz-error">{detailError} <Button variant="quiet" disabled={busy} onClick={() => void perform(async () => {
            const details = await loadDetails(current.id, offset);
            setUsers(details.users);
            setAudit(details.audit);
            setUsage(details.usage);
            setDetailError("");
          })}>Retry</Button></p>}
          {loadingDetails && <p role="status" className="biz-empty">Loading business data…</p>}
          {!loadingDetails && !detailError && view === "Users" && <>
            <div className="biz-row"><h3>Users</h3><p>{current.active_user_count.toLocaleString()} active / {current.user_count.toLocaleString()} total</p></div>
            {users.length === 0 ? <p className="biz-empty">Provision a user through the Business API to see their key here.</p> :
              <div className="biz-table" tabIndex={0} aria-label="User keys"><table>
                <thead><tr><th scope="col">External user ID</th><th scope="col">Status</th><th scope="col">Limit</th><th scope="col">OpenRouter usage</th></tr></thead>
                <tbody>{users.map((user) => <tr key={user.user_id}>
                  <th scope="row"><strong>{user.external_user_id}</strong><code>{user.user_id}</code></th>
                  <td><BusinessStatus text={user.status ?? (user.byok_configured ? "BYOK connected" : "No active key")} />{user.status && user.byok_configured && <span> · BYOK connected</span>}</td><td>{dollars(user.limit)}</td>
                  <td>{user.key_hash && user.status !== "revoked" ? <Button variant="quiet" disabled={busy} type="button" onClick={() => void perform(async () => {
                    const result = await api<{ data: { usage?: number; usage_daily?: number; usage_monthly?: number } }>(path + "/keys/" + encodeURIComponent(user.key_hash!));
                    setKeyUsage({ user: user.external_user_id, usage: result.data.usage, daily: result.data.usage_daily, monthly: result.data.usage_monthly });
                  })}>View usage</Button> : "—"}</td>
                </tr>)}</tbody>
              </table></div>}
            {keyUsage && <div className="biz-block" role="status"><h3>{keyUsage.user} · key-wide spend</h3>
              <BusinessMetrics items={[["Total", dollars(keyUsage.usage)], ["Today", dollars(keyUsage.daily)], ["This month", dollars(keyUsage.monthly)]]} /></div>}
            {current.user_count > 25 && <div className="biz-row"><span>Page {offset / 25 + 1} of {Math.ceil(current.user_count / 25)}</span>
              <div className="biz-actions"><Button variant="quiet" disabled={offset === 0 || busy} onClick={() => setOffset(offset - 25)}>Previous</Button>
                <Button variant="quiet" disabled={offset + 25 >= current.user_count || busy} onClick={() => setOffset(offset + 25)}>Next</Button></div></div>}
          </>}
          {!loadingDetails && !detailError && view === "Usage" && <>
            <h3>Usage through Rotakey</h3>
            {usage && <><BusinessMetrics items={[["30-day requests", usage.request_count.toLocaleString()], ["Pending settlement", usage.pending_count.toLocaleString()], ["30-day cost", dollars(usage.cost_usd)]]} />
              <div className="biz-row biz-block"><span>Lifetime observed cost</span><strong>{dollars(current.observed_cost_usd)}</strong></div></>}
            <p>Calls sent directly to OpenRouter appear in each user’s key-wide usage.</p>
          </>}
          {!loadingDetails && !detailError && view === "Activity" && <>
            <div className="biz-row"><h3>Business activity</h3>
              <Button variant="quiet" disabled={busy} onClick={() => void perform(async () => {})}><RefreshCw size={15} /> Refresh activity</Button>
            </div>
            {audit.length === 0 ? <p className="biz-empty">No management events yet.</p> :
              <ol className="biz-activity">{audit.map((entry) => <li key={entry.id}>
                <span className="biz-activity-icon"><Check size={14} aria-hidden="true" /></span>
                <div><strong>{activityLabel(entry.action)}</strong>
                  {entry.subject && entry.subject !== entry.details?.revision && <code>{entry.subject}</code>}
                  {entry.details?.public_id && <code>{entry.details.public_id}</code>}
                  {entry.details?.public_name && <p>{entry.details.public_name}</p>}
                  {entry.details?.model_count != null && <p>{entry.details.model_count.toLocaleString()} models</p>}
                  {entry.details?.revision && <a href={businessModelsAPI + "?revision=" + encodeURIComponent(entry.details.revision)} target="_blank" rel="noreferrer">Snapshot {entry.details.revision.slice(0, 12)}</a>}
                </div>
                <time dateTime={entry.created_at}>{new Date(entry.created_at).toLocaleString()}</time>
                <BusinessStatus text={entry.status === 0 ? "No response" : entry.action === "business.catalog_webhook.unacknowledged" ? "No acknowledgement" : String(entry.status)} />
              </li>)}</ol>}
          </>}
        </div>}
      </section>
    </div>
  </div>;
}

const businessViews = ["Connection", "Models", "Users", "Usage", "Activity", "Settings"] as const;
type BusinessView = typeof businessViews[number];

function BusinessStatus({ text }: { text: string }) {
  const label = text.replaceAll("_", " ");
  const positive = text === "Verified" || text.toLowerCase() === "active" || /^2\d\d$/.test(text);
  return <span className="biz-status" data-positive={positive}><span aria-hidden="true" />{label}</span>;
}

function dollars(value?: string | number | null) {
  if (value == null) return "—";
  return "$" + Number(value).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 6 });
}

function BusinessMetrics({ items }: { items: [string, string][] }) {
  return <dl className="biz-metrics">{items.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>;
}

function activityLabel(action: string) {
  const label = action.replaceAll(".", " ").replaceAll("_", " ");
  return label.charAt(0).toUpperCase() + label.slice(1);
}
