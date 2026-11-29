import { useCallback, useEffect, useState } from "react";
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
  limit: string | null;
};

type Audit = { action: string; subject: string; status: number; created_at: string };
type Usage = { request_count: number; pending_count: number; cost_usd: string | null };

export function BusinessPage({ notify }: { notify: (message: string, tone?: "success" | "danger") => void }) {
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
  }, []);

  useEffect(() => {
    void reload().catch((error: unknown) => notify(errorMessage(error), "danger"));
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
  }, [selected, offset, loadDetails]);

  const select = (business?: Business) => {
    setSelected(business?.id ?? "");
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

  return <section aria-label="Business">
    <header className="page-header">
      <div><h1>Business</h1><p>Connect an OpenRouter workspace and provision keys for your customers.</p></div>
      <button type="button" disabled={busy} onClick={() => select()}>Add business</button>
    </header>
    {businesses.length > 0 && <ul aria-label="Businesses">
      {businesses.map((business) => <li key={business.id}>
        <button type="button" disabled={busy} aria-pressed={selected === business.id} onClick={() => select(business)}>
          {business.name} · {business.active_user_count} active · {business.user_count} total
        </button>
      </li>)}
    </ul>}
    <div className="panel">
      <h2>{current ? current.name : "New business"}</h2>
      <form onSubmit={(event) => {
        event.preventDefault();
        void perform(async () => {
          const payload = { name, workspace_id: workspace, management_key: management, workspace_writes: writes, max_running: cap };
          if (current) {
            await api(base + "/" + current.id, { method: "PATCH", json: payload });
            setManagement("");
            notify("Business settings saved.", "success");
          } else {
            const created = await api<{ id: string }>(base, { method: "POST", json: payload });
            setSelected(created.id);
            setManagement("");
            notify("Business added.", "success");
          }
        });
      }}>
        <p><label>Business name <input required maxLength={120} value={name} onChange={(event) => setName(event.target.value)} /></label></p>
        <p><label>OpenRouter workspace ID <input required readOnly={Boolean(current)} value={workspace} onChange={(event) => setWorkspace(event.target.value)} /></label></p>
        <p><label>{current ? "Replace Management Key" : "OpenRouter Management Key"} <input type="password" required={!current}
          autoComplete="new-password" value={management} onChange={(event) => setManagement(event.target.value)} /></label></p>
        <p><label>Maximum running requests <input type="number" required min={1} max={1000} value={cap} onChange={(event) => setCap(Number(event.target.value))} /></label></p>
        <p><label><input type="checkbox" checked={writes} onChange={(event) => setWrites(event.target.checked)} /> Allow workspace settings writes</label></p>
        <button disabled={busy} type="submit">{current ? "Save settings" : "Create business"}</button>
      </form>
    </div>
    {current && <div className="panel">
      <h2>Connection</h2>
      <p>Base URL <code>{location.origin}{current.base_path}</code></p>
      <p>{current.verified_at ? "Metadata access verified" : "Verification pending"} · {current.has_token ? "Business token active" : "No business token"}</p>
      <button disabled={busy} type="button" onClick={() => void perform(async () => {
        await api(base + "/" + current.id + "/verify", { method: "POST", json: {} });
        notify("Workspace metadata access verified.", "success");
      })}>Verify connection</button>{" "}
      <button disabled={busy} type="button" onClick={() => {
        if (current.has_token && !window.confirm("Replace the current business token? Update the Torve backend immediately.")) return;
        void perform(async () => {
          const result = await api<{ token: string }>(base + "/" + current.id + "/token", { method: "POST", json: {} });
          setToken(result.token);
        });
      }}>{current.has_token ? "Rotate business token" : "Create business token"}</button>{" "}
      {current.has_token && <button disabled={busy} type="button" onClick={() => {
        if (!window.confirm("Revoke the current business token? Torve calls will stop until a new token is configured.")) return;
        void perform(async () => {
          await api(base + "/" + current.id + "/token", { method: "DELETE" });
          setToken("");
        });
      }}>Revoke business token</button>}
      {token && <p><label>Copy this token to the Torve backend <input readOnly value={token} onFocus={(event) => event.target.select()} /></label>{" "}
        <button type="button" onClick={() => setToken("")}>Hide token</button></p>}
    </div>}
    {current && <>
      {detailError && <p role="alert">{detailError}</p>}
      {loadingDetails && <p role="status">Loading business data…</p>}
      <div className="panel">
        <h2>Users</h2>
        <p>{current.active_user_count} active · {current.user_count} total</p>
        <table><thead><tr><th>Torve user ID</th><th>Rotakey user ID</th><th>Key status</th><th>Limit (USD)</th><th>Upstream usage</th></tr></thead>
          <tbody>{users.map((user) => <tr key={user.user_id}><td>{user.external_user_id}</td><td><code>{user.user_id}</code></td>
            <td>{user.status ?? "Provisioning pending"}</td><td>{user.limit ?? "—"}</td>
            <td>{user.key_hash && user.status !== "revoked" && <button disabled={busy} type="button" onClick={() => void perform(async () => {
              const result = await api<{ data: { usage?: number; usage_daily?: number; usage_monthly?: number } }>(
                base + "/" + current.id + "/keys/" + encodeURIComponent(user.key_hash!));
              setKeyUsage({ user: user.external_user_id, usage: result.data.usage, daily: result.data.usage_daily, monthly: result.data.usage_monthly });
            })}>View key-wide usage</button>}</td></tr>)}</tbody></table>
        {keyUsage && <p role="status">{keyUsage.user} · OpenRouter key-wide spend (USD) · Total {keyUsage.usage ?? "—"} · Daily {keyUsage.daily ?? "—"} · Monthly {keyUsage.monthly ?? "—"}</p>}
        <button type="button" disabled={offset === 0 || loadingDetails || busy} onClick={() => setOffset(offset - 25)}>Previous</button>{" "}
        <button type="button" disabled={offset + 25 >= current.user_count || loadingDetails || busy} onClick={() => setOffset(offset + 25)}>Next</button>
      </div>
      <div className="panel">
        <h2>Usage</h2>
        <p>Lifetime observed cost (USD) {current.observed_cost_usd ?? "—"}</p>
        {usage && <p>Last 30 days · {usage.request_count} requests · {usage.pending_count} pending · {usage.cost_usd ?? "—"} USD</p>}
      </div>
      <div className="panel">
        <h2>Management history</h2>
        {audit.length === 0 ? <p>No management activity yet.</p> : <ul>{audit.map((entry, index) =>
          <li key={index}>{new Date(entry.created_at).toLocaleString()} · {entry.action} · {entry.status} {entry.subject && <code>{entry.subject}</code>}</li>)}</ul>}
      </div>
    </>}
  </section>;
}
