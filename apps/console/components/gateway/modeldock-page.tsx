"use client";

import { Button } from "@heroui/react";
import { Cable, Plus } from "lucide-react";
import { useCallback, useEffect, useState, type FormEvent } from "react";

import { Dialog, Field, inputClass, PageHeader, type APIState } from "@/components/foundation/resource-ui";
import { changeModelDock, ControlPlaneError, getModelDock, listModelDockOffers, listPrices, removeModelDockModel, saveModelDock, setModelDockModel, setPrice, testModelDockModel } from "@/lib/control-plane";
import type { ModelPrice } from "@/types/billing";
import type { ModelDockConnection, ModelDockModel, ModelDockModelTest, ModelDockOffer } from "@/types/modeldock";

const time = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false, timeZone: "Asia/Shanghai" });

const quietButton = "h-9 border border-veil/8 bg-veil/[0.025] px-3 text-xs text-slate-300";
const rowAction = "text-[11px] text-brand-300 hover:text-brand-200 disabled:opacity-40";

function message(failure: unknown) {
  return failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.";
}

function money(micros: number, currency: string) {
  return new Intl.NumberFormat("zh-CN", { style: "currency", currency, minimumFractionDigits: 2, maximumFractionDigits: 6 }).format(micros / 1_000_000);
}

function ConnectionDialog({ current, onClose, onSaved }: { current: ModelDockConnection | null; onClose: () => void; onSaved: (connection: ModelDockConnection) => void }) {
  const [baseUrl, setBaseUrl] = useState(current?.baseUrl ?? "");
  const [key, setKey] = useState("");
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState("");

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    setChecking(true);
    try {
      onSaved((await saveModelDock({ baseUrl, key })).data);
    } catch (failure) {
      setError(message(failure));
      setChecking(false);
    }
  }

  return (
    <Dialog title={current ? "Change address or key" : "Connect ModelDock"} description="Both are checked by asking ModelDock for its models. If that fails, nothing is saved."
      submitLabel={checking ? "Checking..." : "Check and save"} canSubmit={!checking && Boolean(baseUrl.trim() && key.trim())} onClose={onClose} onSubmit={submit}>
      <Field label="Address">
        <input autoFocus={!current} value={baseUrl} onChange={(event) => setBaseUrl(event.target.value)} placeholder="https://modeldock.example.com/v1" inputMode="url" spellCheck={false} className={inputClass} />
      </Field>
      {baseUrl.trim().toLowerCase().startsWith("http://") && <p className="text-xs leading-5 text-amber-300">Without HTTPS, the key and your customers&apos; requests can be read on the way. Use this only inside a private network.</p>}
      <Field label="Key">
        <input autoFocus={Boolean(current)} type="password" autoComplete="new-password" value={key} onChange={(event) => setKey(event.target.value)} spellCheck={false} className={inputClass} />
      </Field>
      <p className="text-xs leading-5 text-slate-500">{current ? "Enter the key again even if only the address changes. " : ""}It is stored encrypted, and nobody can view it afterwards.</p>
      {error && <p role="alert" className="text-xs leading-5 text-rose-300">{error}</p>}
    </Dialog>
  );
}

type Draft = { name: string; id?: string; provider?: string; contextWindow: string; maxOutputTokens: string; input: string; cached: string; output: string };

const toMicros = (value: string) => value.trim() === "" ? NaN : Math.round(Number(value) * 1_000_000);

function ModelDialog({ model, price, others, onClose, onSaved }: { model: ModelDockModel | null; price?: ModelPrice; others: ModelDockModel[]; onClose: () => void; onSaved: (model: ModelDockModel, price: ModelPrice | undefined, problem: string) => void }) {
  const [draft, setDraft] = useState<Draft>({
    name: model?.name ?? "", id: model?.id, provider: model?.provider,
    contextWindow: model ? String(model.contextWindow) : "", maxOutputTokens: model ? String(model.maxOutputTokens) : "",
    input: price ? String(price.inputMicrosPerMillion / 1_000_000) : "", cached: price ? String(price.cachedInputMicrosPerMillion / 1_000_000) : "", output: price ? String(price.outputMicrosPerMillion / 1_000_000) : "",
  });
  const [offers, setOffers] = useState<ModelDockOffer[] | null>(null);
  const [offersError, setOffersError] = useState("");
  const [ownEngine, setOwnEngine] = useState(false);
  const [move, setMove] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const currency = price?.currency ?? "CNY";

  useEffect(() => {
    const controller = new AbortController();
    listModelDockOffers(controller.signal)
      .then(({ data }) => setOffers(data))
      .catch((failure: unknown) => { if (!controller.signal.aborted) { setOffers([]); setOffersError(message(failure)); } });
    return () => controller.abort();
  }, []);

  const change = (field: keyof Draft) => (event: { target: { value: string } }) => setDraft({ ...draft, [field]: event.target.value });

  // ModelDock's list suggests what customers see, until somebody types it.
  const offer = offers?.find((item) => item.name === draft.name);
  const id = (draft.id ?? offer?.name ?? "").trim();
  const provider = (draft.provider ?? offer?.provider ?? "").trim();
  const limits = [Number(draft.contextWindow), Number(draft.maxOutputTokens)];
  const prices = { inputMicrosPerMillion: toMicros(draft.input), cachedInputMicrosPerMillion: toMicros(draft.cached), outputMicrosPerMillion: toMicros(draft.output) };
  const complete = Boolean(draft.name.trim() && id && provider) && limits.every((value) => Number.isInteger(value) && value > 0)
    && limits[1] <= limits[0] && Object.values(prices).every((value) => value >= 0);
  const duplicate = !model && others.some((item) => item.id === id);
  const samePrice = price !== undefined && Object.entries(prices).every(([field, value]) => price[field as keyof typeof prices] === value);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    setSaving(true);
    try {
      const { data } = await setModelDockModel({ name: draft.name, id, provider, contextWindow: limits[0], maxOutputTokens: limits[1], move });
      if (samePrice) return onSaved(data, price, "");
      // Without a price nobody can use the model, so a failure here is safe.
      await setPrice({ modelId: data.id, currency, ...prices })
        .then((result) => onSaved(data, result.data, ""), (failure: unknown) => onSaved(data, price, `The model is saved, but its price is not: ${message(failure)}`));
    } catch (failure) {
      if (failure instanceof ControlPlaneError && failure.code === "model_on_own_engine") setOwnEngine(true);
      else setError(message(failure));
      setSaving(false);
    }
  }

  return (
    <Dialog title={model ? `Edit ${model.id}` : "Add a model"} description="Customers can use it as soon as it has a price and their key allows it."
      submitLabel={saving ? "Saving..." : model ? "Save" : "Save and test"} canSubmit={!saving && complete && !duplicate && (!ownEngine || move)} onClose={onClose} onSubmit={submit}>
      <Field label="ModelDock's model">
        <input autoFocus list="modeldock-offers" value={draft.name} onChange={(event) => { change("name")(event); setOwnEngine(false); }} placeholder={offers ? "Type to search" : "Loading ModelDock's models..."} spellCheck={false} className={inputClass} />
      </Field>
      <datalist id="modeldock-offers">{offers?.map((offer) => <option key={offer.name} value={offer.name}>{others.some((item) => item.name === offer.name) ? "Already for sale" : offer.provider}</option>)}</datalist>
      {offersError && <p className="text-xs leading-5 text-amber-300">ModelDock&apos;s list is not available, so type the exact name. {offersError}</p>}
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Name customers use"><input value={draft.id ?? id} disabled={Boolean(model)} onChange={(event) => { change("id")(event); setOwnEngine(false); }} spellCheck={false} className={`${inputClass} disabled:opacity-60`} /></Field>
        <Field label="Maker"><input value={draft.provider ?? provider} onChange={change("provider")} placeholder="Shown to customers" className={inputClass} /></Field>
        <Field label="Context window (tokens)"><input type="number" min="1" step="1" value={draft.contextWindow} onChange={change("contextWindow")} placeholder="128000" className={inputClass} /></Field>
        <Field label="Longest answer (tokens)"><input type="number" min="1" step="1" value={draft.maxOutputTokens} onChange={change("maxOutputTokens")} placeholder="8192" className={inputClass} /></Field>
      </div>
      <fieldset>
        <legend className="mb-1.5 text-[11px] font-medium text-slate-400">Price for customers in {currency}, per 1 million tokens</legend>
        <div className="grid gap-4 sm:grid-cols-3">
          <Field label="Input"><input type="number" min="0" step="any" value={draft.input} onChange={change("input")} className={inputClass} /></Field>
          <Field label="Cached input"><input type="number" min="0" step="any" value={draft.cached} onChange={change("cached")} className={inputClass} /></Field>
          <Field label="Output"><input type="number" min="0" step="any" value={draft.output} onChange={change("output")} className={inputClass} /></Field>
        </div>
      </fieldset>
      {limits[1] > limits[0] && limits[0] > 0 && <p className="text-xs text-amber-300">The longest answer must fit into the context window.</p>}
      {duplicate && <p className="text-xs text-amber-300">{id} is already for sale. Edit it in the list, or choose another name.</p>}
      {ownEngine && (
        <label className="flex items-start gap-2.5 rounded-xl border border-amber-400/20 bg-amber-400/10 p-3 text-xs leading-5 text-amber-200">
          <input type="checkbox" checked={move} onChange={(event) => setMove(event.target.checked)} className="mt-1 accent-brand-500" />
          <span><span className="font-medium">{id}</span> is already in your model list, but not as a ModelDock model. Tick this to send all its requests to ModelDock from now on. They then leave your servers.</span>
        </label>
      )}
      {error && <p role="alert" className="text-xs leading-5 text-rose-300">{error}</p>}
    </Dialog>
  );
}

function ConnectionPanel({ connection, busy, onAct, onChange }: { connection: ModelDockConnection; busy: boolean; onAct: (action: "test" | "enable" | "disable") => void; onChange: () => void }) {
  const { lastCheck: check } = connection;
  return (
    <section className="glass-panel rounded-2xl">
      <div className="flex flex-col gap-3 border-b border-veil/8 px-5 py-4 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex items-center gap-3">
          <span className={`size-2.5 rounded-full ${connection.enabled ? "bg-emerald-400" : "bg-slate-500"}`} />
          <div>
            <h2 className="text-sm font-medium text-slate-100">{connection.enabled ? "ModelDock is on" : "ModelDock is off"}</h2>
            <p className="mt-0.5 text-xs text-slate-500">{connection.enabled ? "Requests for the models below go to ModelDock." : "Customers get “temporarily unavailable” for the models below and pay nothing."}</p>
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button isDisabled={busy} variant="tertiary" className={quietButton} onPress={() => onAct("test")}>Test connection</Button>
          <Button isDisabled={busy} variant="tertiary" className={quietButton} onPress={onChange}>Change address or key</Button>
          {connection.enabled
            ? <Button isDisabled={busy} variant="tertiary" className="h-9 border border-rose-400/20 bg-rose-400/[0.06] px-3 text-xs text-rose-300" onPress={() => { if (window.confirm("Turn ModelDock off? Customers cannot use its models until you turn it on again. Your own models keep working.")) onAct("disable"); }}>Turn off</Button>
            : <Button isDisabled={busy} className="h-9 bg-brand-500 px-3 text-xs text-white" onPress={() => onAct("enable")}>Turn on</Button>}
        </div>
      </div>
      <dl className="grid gap-x-8 gap-y-4 px-5 py-4 text-xs md:grid-cols-3">
        <div className="min-w-0"><dt className="text-slate-500">Address</dt><dd className="mt-1 font-mono break-all text-slate-200">{connection.baseUrl}</dd></div>
        <div><dt className="text-slate-500">Key</dt><dd className="mt-1 text-slate-200">Saved {time.format(new Date(connection.keySavedAt))}. It cannot be viewed.</dd></div>
        <div>
          <dt className="text-slate-500">Last check, {time.format(new Date(check.checkedAt))}</dt>
          <dd role="status" className={`mt-1 ${check.ok ? "text-emerald-300" : "text-rose-300"}`}>{check.ok ? `Passed in ${check.latencyMs.toLocaleString()} ms. ModelDock offers ${check.modelCount.toLocaleString()} models.` : check.message}</dd>
        </div>
      </dl>
    </section>
  );
}

function testColor(test: ModelDockModelTest) {
  return !test.ok ? "text-rose-300" : test.reportsUsage ? "text-emerald-300" : "text-amber-300";
}

export function ModelDockPage() {
  const [connection, setConnection] = useState<ModelDockConnection | null>(null);
  const [models, setModels] = useState<ModelDockModel[]>([]);
  const [prices, setPrices] = useState<Map<string, ModelPrice>>(new Map());
  const [tests, setTests] = useState<Record<string, ModelDockModelTest | "running">>({});
  const [apiState, setAPIState] = useState<APIState>("connecting");
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [connecting, setConnecting] = useState(false);
  const [editing, setEditing] = useState<ModelDockModel | "new" | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    Promise.all([getModelDock(controller.signal), listPrices(controller.signal)])
      .then(([{ data }, { data: versions }]) => {
        const current = new Map<string, ModelPrice>();
        // The newest version comes first. Contract prices of one customer are not shown here.
        for (const price of versions) if (!price.organizationId && !current.has(price.modelId)) current.set(price.modelId, price);
        setConnection(data.connection);
        setModels(data.models);
        setPrices(current);
        setLoaded(true);
        setAPIState("connected");
      })
      .catch((failure: unknown) => { if (!controller.signal.aborted) { setError(message(failure)); setAPIState("connected"); } });
    return () => controller.abort();
  }, []);

  async function act(action: () => Promise<void>) {
    setError("");
    setAPIState("saving");
    try { await action(); } catch (failure) { setError(message(failure)); }
    setAPIState("connected");
  }

  const test = useCallback(async (id: string) => {
    setTests((current) => ({ ...current, [id]: "running" }));
    const result = await testModelDockModel(id).then(({ data }) => data, (failure: unknown) => ({ ok: false, reportsUsage: false, latencyMs: 0, message: message(failure) }));
    setTests((current) => ({ ...current, [id]: result }));
  }, []);

  function saved(model: ModelDockModel, price: ModelPrice | undefined, problem: string) {
    const added = editing === "new";
    setModels((current) => [...current.filter((item) => item.id !== model.id), model].sort((a, b) => a.id.localeCompare(b.id)));
    if (price) setPrices((current) => new Map(current).set(model.id, price));
    setEditing(null);
    setError(problem);
    if (added) void test(model.id);
  }

  const busy = apiState === "saving";
  return (
    <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
      <PageHeader eyebrow="Gateway" title="ModelDock" icon={Cable} apiState={apiState}
        description="The only outside system that may answer customer requests. All other models run on your own engine, and their requests never leave your servers."
        action={connection && <Button onPress={() => setEditing("new")} className="h-9 gap-2 bg-brand-500 px-3 text-xs text-white"><Plus size={14} /> Add model</Button>} />
      {error && <p role="alert" className="rounded-xl border border-rose-400/20 bg-rose-400/10 px-4 py-3 text-xs leading-5 text-rose-200">{error}</p>}
      {!loaded ? !error && <p className="glass-panel rounded-2xl p-8 text-center text-xs text-slate-500">Loading...</p>
        : !connection ? (
          <section className="glass-panel flex flex-col items-start gap-4 rounded-2xl p-6">
            <div>
              <h2 className="text-sm font-medium text-slate-100">ModelDock is not connected yet</h2>
              <p className="mt-1 max-w-2xl text-xs leading-5 text-slate-400">You need ModelDock&apos;s address and one key for AetherGate. Afterwards you choose which of its models customers can buy, under which name and at which price.</p>
            </div>
            <Button className="h-9 bg-brand-500 px-4 text-xs text-white" onPress={() => setConnecting(true)}>Connect ModelDock</Button>
          </section>
        ) : (
          <ConnectionPanel connection={connection} busy={busy} onChange={() => setConnecting(true)} onAct={(action) => void act(async () => setConnection((await changeModelDock(action)).data))} />
        )}
      {loaded && (connection || models.length > 0) && (
        <section className="glass-panel min-w-0 overflow-hidden rounded-2xl">
          <div className="border-b border-veil/8 px-5 py-4">
            <h2 className="text-sm font-medium text-slate-100">Models for sale</h2>
            <p className="mt-0.5 text-xs text-slate-500">Customers see only the name in the first column, never ModelDock.</p>
          </div>
          {models.length === 0 ? <p className="p-8 text-center text-xs text-slate-500">No ModelDock model is for sale yet. Add the first one.</p> : (
            <div className="overflow-x-auto">
              <table aria-label="ModelDock models for sale" className="w-full text-xs whitespace-nowrap text-slate-300 tabular-nums">
                <thead><tr className="text-[11px] text-slate-500 [&_th]:px-5 [&_th]:py-3 [&_th]:text-left [&_th]:font-medium"><th>Name for customers</th><th>ModelDock&apos;s model</th><th>Maker</th><th>Context / longest answer</th><th>Price per 1M: input / cached / output</th><th>Actions</th></tr></thead>
                {models.map((model) => {
                  const price = prices.get(model.id);
                  const result = tests[model.id];
                  return (
                    <tbody key={model.id} className="border-t border-veil/6 [&_td]:px-5 [&_td]:py-3">
                      <tr>
                        <td className="font-medium text-slate-100">{model.id}</td>
                        <td className="font-mono text-[11px]">{model.name}</td>
                        <td>{model.provider}</td>
                        <td>{model.contextWindow.toLocaleString()} / {model.maxOutputTokens.toLocaleString()}</td>
                        <td>{price ? [price.inputMicrosPerMillion, price.cachedInputMicrosPerMillion, price.outputMicrosPerMillion].map((micros) => money(micros, price.currency)).join(" / ") : <span className="text-amber-300">No price yet, so nobody can use it</span>}</td>
                        <td>
                          <div className="flex gap-3">
                            <button type="button" className={rowAction} disabled={result === "running"} onClick={() => void test(model.id)}>{result === "running" ? "Testing..." : "Test"}</button>
                            <button type="button" className={rowAction} onClick={() => setEditing(model)}>Edit</button>
                            <button type="button" className="text-[11px] text-rose-300 hover:text-rose-200 disabled:opacity-40" disabled={busy} onClick={() => { if (window.confirm(`Stop selling ${model.id}? Customers can no longer use it from now on. Its prices and history stay.`)) void act(async () => { await removeModelDockModel(model.id); setModels((current) => current.filter((item) => item.id !== model.id)); }); }}>Remove</button>
                          </div>
                        </td>
                      </tr>
                      {result && result !== "running" && <tr><td colSpan={6} role="status" className={`!pt-0 whitespace-normal ${testColor(result)}`}>{result.message}{result.latencyMs > 0 && ` The test took ${result.latencyMs.toLocaleString()} ms.`}</td></tr>}
                    </tbody>
                  );
                })}
              </table>
            </div>
          )}
        </section>
      )}
      {connecting && <ConnectionDialog current={connection} onClose={() => setConnecting(false)} onSaved={(next) => { setConnection(next); setConnecting(false); setError(""); }} />}
      {editing && <ModelDialog model={editing === "new" ? null : editing} price={editing === "new" ? undefined : prices.get(editing.id)} others={models} onClose={() => setEditing(null)} onSaved={saved} />}
    </div>
  );
}
