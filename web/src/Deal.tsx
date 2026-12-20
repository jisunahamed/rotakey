import { useEffect, useState } from "react";
import { KeyRound, Tags } from "lucide-react";
import { Button, Sheet, Field, FieldPair, FieldStack, useConfirm } from "./ui";
import { dealAPI } from "./lib/deal";
import { errorMessage } from "./lib/format";
import type { Settings, Provider, ModelRoute } from "./types";

type Price = { input_per_million_usd: number; output_per_million_usd: number; request_usd: number };
type Rates = Record<string, Price>;
type Notify = (msg: string, tone?: "success" | "danger") => void;

export function DealAccess({ notify }: { notify: Notify }) {
  const ask = useConfirm();
  const [prefix, setPrefix] = useState<string>();
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    dealAPI<Settings>("/api/admin/settings").then(s => setPrefix(s.gateway_key_prefix))
      .catch(e => notify(errorMessage(e), "danger"));
  }, [notify]);
  async function rotate() {
    if (prefix && !await ask({ title: "Rotate the Deal key?", body: "Clients using the old Deal key will lose access immediately. Other gateway keys stay active.", confirmLabel: "Rotate Deal key" })) return;
    setBusy(true);
    try {
      const data = await dealAPI<{gateway_key:string}>("/api/admin/access/rotate", {method:"POST"});
      setKey(data.gateway_key);
      setPrefix(data.gateway_key.slice(0,11));
    } catch(e) { notify(errorMessage(e), "danger"); }
    finally { setBusy(false); }
  }
  return <>
    <Button variant="quiet" onClick={() => void rotate()} disabled={busy || prefix === undefined}><KeyRound size={15} />{prefix ? "Rotate " + prefix + "â€¦" : "Create Deal key"}</Button>
    {key && <Sheet title="Save your Deal key" eyebrow="Deal access" onClose={() => setKey("")}>
      <FieldStack>
        <p>Copy this key now. You can only see it once. Use it as a bearer token with the existing /v1 endpoint.</p>
        <Field label="Deal API key"><input readOnly value={key} onFocus={e => e.target.select()} /></Field>
        <Button onClick={() => void navigator.clipboard.writeText(key).then(() => notify("Deal key copied.")).catch(() => notify("Select the key and copy it manually.", "danger"))}>Copy key</Button>
      </FieldStack>
    </Sheet>}
  </>;
}

export function DealRates({provider, onRefresh, notify}: {provider:Provider;onRefresh:()=>void;notify:Notify}) {
  const [rates,setRates]=useState<Rates>();
  const [selected,setSelected]=useState("");
  const [query,setQuery]=useState("");
  const [error,setError]=useState("");
  const [refresh,setRefresh]=useState(0);
  useEffect(()=>{
    let active=true;
    dealAPI<Rates>("/api/admin/prices").then(value=>{if(active){setRates(value);setError("");}})
      .catch(e=>{if(active)setError(errorMessage(e));});
    return ()=>{active=false;};
  },[refresh,provider.models.length]);
  const model=provider.models.find(m=>m.id===selected);
  const shown=provider.models.filter(m=>[m.public_alias,m.capability_profile?.display_name].some(v=>v?.toLowerCase().includes(query.trim().toLowerCase())));
  const priced=provider.models.filter(m=>rates?.[m.id]).length;
  return <details className="deal-rates" open={!!rates && priced<provider.models.length}>
    <summary><Tags size={16}/> Deal pricing <small>{rates ? priced + " / " + provider.models.length + " priced" : "Load rates"}</small></summary>
    <p>Set the discounted supplier cost and customer price. Only priced, enabled and verified routes appear with the Deal key.</p>
    {error && <p role="alert">{error} <button className="link-button" onClick={()=>setRefresh(v=>v+1)}>Retry</button></p>}
    {provider.models.length>5 && <input type="search" aria-label="Find a Deal model" placeholder="Find a model" value={query} onChange={e=>setQuery(e.target.value)} />}
    <div className="deal-price-list">
    {rates && shown.map(m=>{
      const p=rates[m.id];
      return <button key={m.id} type="button" onClick={()=>setSelected(m.id)}>
        <span><strong>{m.capability_profile?.display_name}</strong><br /><code>{m.public_alias}</code></span>
        <span>{p ? "$"+p.input_per_million_usd+" in Â· $"+p.output_per_million_usd+" out / 1M"+(p.request_usd?" Â· $"+p.request_usd+" / "+(m.capability_profile?.qubax_unit === "image" ? "image" : "call"):"") : "Set price"}</span>
      </button>;
    })}
    </div>
    {model && rates && <PriceEditor model={model} price={rates[model.id]} onClose={()=>setSelected("")} onSave={value=>{
      const updated={...rates};
      if(value)updated[model.id]=value;else delete updated[model.id];
      setRates(updated); setSelected("");onRefresh();notify(value?"Deal pricing saved.":"Model withdrawn from Deal.");
    }}/>}
  </details>;
}

function PriceEditor({model,price,onClose,onSave}:{model:ModelRoute;price?:Price;onClose:()=>void;onSave:(p?:Price)=>void}) {
  const [buy,setBuy]=useState<Price>({input_per_million_usd:model.input_cost_per_million_usd, output_per_million_usd:model.output_cost_per_million_usd, request_usd:model.request_cost_usd??0});
  const [sell,setSell]=useState<Price>(price??{input_per_million_usd:0,output_per_million_usd:0,request_usd:0});
  const [busy,setBusy]=useState(false);
  const [error,setError]=useState("");
  const ask=useConfirm();
  async function save(remove=false){
    if(remove && !await ask({title:"Withdraw this model?",body:"The Deal key will no longer list or route this model. Supplier settings stay saved.",confirmLabel:"Withdraw"}))return;
    setBusy(true);
    try {
      const saved=await dealAPI<Price>("/api/admin/prices/"+model.id,remove?{method:"DELETE"}:{method:"PUT",json:{buy,sell}});
      onSave(saved);
    } catch(e){ setError(errorMessage(e));setBusy(false); }
  }
  const fields=(value:Price,update:(value:Price)=>void)=><FieldPair columns={3}>
    {(["input_per_million_usd","output_per_million_usd","request_usd"] as const).map((k,i)=>
      <Field key={k} label={["Input / 1M","Output / 1M",model.capability_profile?.qubax_unit === "image" ? "Per image" : "Per request"][i]}>
        <input required type="number" step="0.000001" min="0" value={Number.isNaN(value[k])?"":value[k]} onChange={e=>update({...value,[k]:e.target.valueAsNumber})}/>
      </Field>)}
  </FieldPair>;
  return <Sheet title={model.public_alias} eyebrow="Deal pricing Â· USD" onClose={onClose}>
    <form onSubmit={e=>{e.preventDefault();void save();}}>
      <FieldStack>
        <QubaxCatalogDetails model={model} />
        <strong>Supplier cost after discount Â· private</strong>{fields(buy,setBuy)}
        <strong>Customer price after discount Â· published</strong>{fields(sell,setSell)}
        <p>Enter final USD amounts. Use zero for units that do not apply.</p>
        {Object.keys(buy).some(k=>buy[k as keyof Price]>sell[k as keyof Price]) && <p role="status">A customer rate is below your supplier cost.</p>}
        {error && <p role="alert">{error}</p>}
        <div className="button-row"><Button type="submit" disabled={busy}>Save pricing</Button>{price && <Button type="button" variant="quiet" disabled={busy} onClick={()=>void save(true)}>Withdraw model</Button>}</div>
      </FieldStack>
    </form>
  </Sheet>;
}


function QubaxCatalogDetails({ model }: { model: ModelRoute }) {
  const profile = model.capability_profile ?? {};
  if (!profile.qubax_catalog) return null;
  let catalog: Record<string, unknown>;
  try { catalog = JSON.parse(profile.qubax_catalog); } catch { return null; }
  const summary = (catalog.pricing_summary ?? {}) as Record<string, number | null>;
  const rows = [
    ["Input / 1M tokens", "prompt_per_1m", "benchmark_prompt_per_1m", "input_discount_pct"],
    ["Output / 1M tokens", "completion_per_1m", "benchmark_completion_per_1m", "output_discount_pct"],
    ["Per " + (catalog.media_unit ?? "unit"), "sell_per_unit", "benchmark_per_unit", "unit_discount_pct"],
  ].filter(([, , regular, discount]) => (summary[regular] ?? 0) > 0 || summary[discount] != null);
  return <section>
    <h3>{profile.display_name} · Qubax catalog</h3>
    <p>{model.public_alias} · Context {Number(catalog.context_length || 0).toLocaleString()} · Max output {Number(catalog.max_output_length || 0).toLocaleString()}</p>
    <p>Input {String(catalog.input_modalities ?? "—")} · Output {String(catalog.output_modalities ?? "—")}</p>
    <p>Discounted capacity in USD {String(catalog.discounted_liquidity_usd ?? "—")} · Discounted offers {String(catalog.discounted_offer_count ?? "—")}</p>
    {rows.map(([label,rate,regular,discount]) => <p key={label}>{label} · Qubax {summary[rate] == null ? "—" : "$" + summary[rate]} · Benchmark {summary[regular] == null ? "—" : "$" + summary[regular]} · Discount {summary[discount] == null ? "—" : summary[discount] + "%"}</p>)}
    <details><summary>Full capabilities, limits and source pricing</summary><pre style={{whiteSpace:"pre-wrap",overflowWrap:"anywhere"}}>{JSON.stringify(catalog, null, 2)}</pre></details>
  </section>;
}
