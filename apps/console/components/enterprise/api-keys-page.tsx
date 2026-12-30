"use client";

import { Button, Card, Table } from "@heroui/react";
import { CheckCircle2, ChevronRight, Copy, Gauge, KeyRound, Plus, Search, ShieldCheck, ShieldX } from "lucide-react";
import { useEffect, useMemo, useState, type FormEvent } from "react";

import { Dialog, Field, inputClass, selectClass } from "@/components/foundation/resource-ui";
import { ControlPlaneError, createAPIKey, listAPIKeys as listAPIKeysRequest, listModels, listOrganizations, listPrices, revokeAPIKey } from "@/lib/control-plane";
import { apiKeys as seedAPIKeys } from "@/lib/enterprise-data";
import { useCan, useSession } from "@/lib/session";
import type { APIKeyRecord, APIKeyStatus, Organization } from "@/types/enterprise";
import type { ModelRecord } from "@/types/foundation";

type StatusFilter = "all" | APIKeyStatus;

const statusStyles: Record<APIKeyStatus, string> = {
  active: "bg-emerald-400/10 text-emerald-300 ring-emerald-400/20",
  expired: "bg-amber-400/10 text-amber-300 ring-amber-400/20",
  revoked: "bg-rose-400/10 text-rose-300 ring-rose-400/20",
};

function message(failure: unknown) {
  return failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.";
}

function KeyStatusBadge({ status }: { status: APIKeyStatus }) {
  return <span className={`inline-flex rounded-full px-2 py-1 text-[10px] font-medium capitalize ring-1 ring-inset ${statusStyles[status]}`}>{status}</span>;
}

function CreateKeyDialog({ organizations, onClose, onCreated }: { organizations: Organization[]; onClose: () => void; onCreated: (record: APIKeyRecord, secret: string) => void }) {
  const [draft, setDraft] = useState({ organizationId: "", name: "", project: "", rpm: "300", expires: "180" });
  const [models, setModels] = useState<(ModelRecord & { sold: boolean })[] | null>(null);
  const [allowed, setAllowed] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const controller = new AbortController();
    Promise.all([listModels({}, controller.signal), listPrices(controller.signal)])
      .then(([{ data }, { data: prices }]) => {
        const sold = new Set(prices.map((price) => price.modelId));
        setModels(data.filter((model) => model.status === "active" || model.status === "preview")
          .map((model) => ({ ...model, sold: sold.has(model.id) }))
          .sort((a, b) => Number(b.sold) - Number(a.sold) || a.id.localeCompare(b.id)));
      })
      .catch((failure: unknown) => { if (!controller.signal.aborted) { setModels([]); setError(message(failure)); } });
    return () => controller.abort();
  }, []);

  const change = (field: keyof typeof draft) => (event: { target: { value: string } }) => setDraft({ ...draft, [field]: event.target.value });

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError("");
    setSaving(true);
    try {
      const { data, secret } = await createAPIKey({
        organizationId: draft.organizationId, name: draft.name, project: draft.project, models: allowed,
        rpm: Number(draft.rpm), tpm: Number(draft.rpm) * 2_000, createdBy: "", // the API fills in who is signed in
        expiresAt: draft.expires === "never" ? null : new Date(Date.now() + Number(draft.expires) * 86_400_000).toISOString().slice(0, 10),
      });
      onCreated(data, secret);
    } catch (failure) {
      setError(message(failure));
      setSaving(false);
    }
  }

  return (
    <Dialog title="Create API key" description="For one customer and one project. The secret is shown once, right after you create the key." submitLabel={saving ? "Creating..." : "Create key"}
      canSubmit={!saving && Boolean(draft.organizationId && draft.name.trim() && draft.project.trim()) && allowed.length > 0} onClose={onClose} onSubmit={submit}>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Customer"><select autoFocus value={draft.organizationId} onChange={change("organizationId")} className={selectClass}><option value="">Choose a customer</option>{organizations.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}</select></Field>
        <Field label="Project"><input value={draft.project} onChange={change("project")} placeholder="Customer support" className={inputClass} /></Field>
        <Field label="Key name"><input value={draft.name} onChange={change("name")} placeholder="Production application" className={inputClass} /></Field>
        <Field label="Requests per minute"><select value={draft.rpm} onChange={change("rpm")} className={selectClass}>{["60", "120", "300", "600", "900"].map((value) => <option key={value} value={value}>{value}</option>)}</select></Field>
      </div>
      <fieldset>
        <legend className="mb-1.5 text-[11px] font-medium text-slate-400">Models this key may use</legend>
        <div className="max-h-44 space-y-0.5 overflow-y-auto rounded-xl border border-veil/8 bg-well/20 p-2">
          {models?.map((model) => (
            <label key={model.id} className="flex items-center gap-2.5 rounded-lg px-2 py-1.5 text-xs text-slate-300 hover:bg-veil/[0.035]">
              <input type="checkbox" checked={allowed.includes(model.id)} onChange={(event) => setAllowed((current) => event.target.checked ? [...current, model.id] : current.filter((id) => id !== model.id))} className="accent-brand-500" />
              <span className="min-w-0 truncate">{model.id}</span><span className="ml-auto shrink-0 text-[11px] text-slate-500">{!model.sold ? "No price yet" : model.modelDockModel ? "ModelDock" : "Own engine"}</span>
            </label>
          ))}
          {!models?.length && <p className="p-2 text-xs text-slate-500">{models ? "There are no active models." : "Loading models..."}</p>}
        </div>
      </fieldset>
      <Field label="Expires after"><select value={draft.expires} onChange={change("expires")} className={selectClass}><option value="30">30 days</option><option value="90">90 days</option><option value="180">180 days</option><option value="365">1 year</option><option value="never">Never</option></select></Field>
      {error && <p role="alert" className="text-xs leading-5 text-rose-300">{error}</p>}
    </Dialog>
  );
}

function SecretDialog({ secret, onClose }: { secret: string; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  async function copy() {
    await navigator.clipboard.writeText(secret);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  }
  return (
    <div className="fixed inset-0 z-[60] flex items-center justify-center bg-scrim/85 p-4 backdrop-blur-sm" role="dialog" aria-modal="true" aria-label="API key secret">
      <div className="w-full max-w-lg rounded-2xl border border-emerald-400/15 bg-panel shadow-2xl shadow-black/60">
        <div className="p-6 text-center"><span className="mx-auto flex size-11 items-center justify-center rounded-full bg-emerald-400/10 text-emerald-300 ring-1 ring-inset ring-emerald-400/20"><ShieldCheck size={20} /></span><h2 className="mt-4 text-base font-semibold text-heading">API key created</h2><p className="mt-2 text-xs leading-5 text-slate-500">Copy this secret now. For security it will not be shown again.</p><div className="mt-5 break-all rounded-xl border border-veil/8 bg-well/30 p-4 text-left font-mono text-xs leading-5 text-slate-200">{secret}</div><div className="mt-4 flex gap-2"><Button onPress={copy} className="h-9 flex-1 gap-2 bg-brand-500 text-xs text-white">{copied ? <CheckCircle2 size={13} /> : <Copy size={13} />} {copied ? "Copied" : "Copy secret"}</Button><Button onPress={onClose} variant="tertiary" className="h-9 flex-1 border border-veil/8 bg-veil/[0.025] text-xs text-slate-300">I saved it</Button></div></div>
      </div>
    </div>
  );
}

export function APIKeysPage() {
  const { user } = useSession();
  const canManage = useCan("platform.manage");
  // Sample keys are a preview for staff. A customer only ever sees real ones.
  const samples = user.organizationId ? [] : seedAPIKeys;
  const [keys, setKeys] = useState(samples);
  const [organizations, setOrganizations] = useState<Organization[]>([]);
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState<StatusFilter>("all");
  const [selectedId, setSelectedId] = useState(samples[0]?.id ?? "");
  const [createOpen, setCreateOpen] = useState(false);
  const [newSecret, setNewSecret] = useState<string | null>(null);
  const [apiState, setAPIState] = useState<"connecting" | "connected" | "fallback" | "saving">("connecting");
  void apiState;

  useEffect(() => {
    const controller = new AbortController();
    // Staff see the keys of all customers.
    Promise.all([listAPIKeysRequest({ organizationId: user.organizationId }, controller.signal), canManage ? listOrganizations({}, controller.signal) : null])
      .then(([{ data }, customers]) => {
        setKeys(data);
        setOrganizations(customers?.data ?? []);
        setSelectedId((current) => data.some((item) => item.id === current) ? current : (data[0]?.id ?? ""));
        setAPIState("connected");
      })
      .catch((error: unknown) => {
        if (error instanceof DOMException && error.name === "AbortError") return;
        setAPIState("fallback");
      });
    return () => controller.abort();
  }, [user.organizationId, canManage]);

  const filtered = useMemo(() => {
    const normalized = query.trim().toLowerCase();
    return keys.filter((key) => (status === "all" || key.status === status) && (!normalized || [key.name, key.prefix, key.project, key.createdBy, ...key.models].some((value) => value.toLowerCase().includes(normalized))));
  }, [keys, query, status]);
  const selected = keys.find((key) => key.id === selectedId) ?? null;
  const activeCount = keys.filter((key) => key.status === "active").length;
  const totalSpend = keys.reduce((sum, key) => sum + key.spendUsd, 0);

  function created(record: APIKeyRecord, secret: string) {
    setKeys((current) => [record, ...current]);
    setSelectedId(record.id);
    setCreateOpen(false);
    setNewSecret(secret);
  }

  function revokeSelected() {
    if (!selected || selected.status !== "active") return;
    setKeys((current) => current.map((key) => key.id === selected.id ? { ...key, status: "revoked" } : key));
    setAPIState("saving");
    void revokeAPIKey(selected.id).then(({ data }) => {
      setKeys((current) => current.map((key) => key.id === selected.id ? data : key));
      setAPIState("connected");
    }).catch(() => {
      setKeys((current) => current.map((key) => key.id === selected.id ? { ...key, status: "active" } : key));
      setAPIState("fallback");
    });
  }

  return (
    <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
      <section className="flex flex-col gap-4 xl:flex-row xl:items-end xl:justify-between"><div><div className="mb-2 flex items-center gap-2 text-[11px] font-medium tracking-[0.12em] text-brand-300/80 uppercase"><KeyRound size={13} /> Gateway credentials</div><h1 className="text-2xl font-semibold tracking-[-0.035em] text-heading sm:text-3xl">API keys</h1><p className="mt-2 max-w-2xl text-sm leading-6 text-slate-400">Issue project-scoped gateway credentials with model access, rate limits, expiration, rotation, and usage evidence.</p></div>{canManage && <Button onPress={() => setCreateOpen(true)} className="h-9 gap-2 bg-brand-500 px-3 text-xs text-white"><Plus size={14} /> Create API key</Button>}</section>

      <section className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">{[
        { label: "Active keys", value: activeCount.toString(), hint: `${keys.length} total credentials`, icon: KeyRound },
        { label: "Monthly spend", value: `$${totalSpend.toLocaleString(undefined, { maximumFractionDigits: 0 })}`, hint: "Attributed by virtual key", icon: ShieldCheck },
        { label: "Highest RPM", value: Math.max(0, ...keys.map((key) => key.rpm)).toLocaleString(), hint: "Per-key configured limit", icon: Gauge },
        { label: "Revoked / expired", value: (keys.length - activeCount).toString(), hint: "Retained for audit", icon: ShieldX },
      ].map((metric) => { const Icon = metric.icon; return <Card key={metric.label} className="glass-panel px-0 py-0"><Card.Content className="flex items-start justify-between p-4"><div><p className="text-[10px] font-medium tracking-wider text-slate-600 uppercase">{metric.label}</p><p className="mt-2 text-xl font-semibold text-heading">{metric.value}</p><p className="mt-1 text-[10px] text-slate-600">{metric.hint}</p></div><span className="rounded-lg bg-brand-400/8 p-2 text-brand-300 ring-1 ring-inset ring-brand-400/12"><Icon size={15} /></span></Card.Content></Card>; })}</section>

      <Card className="glass-panel px-0 py-0"><Card.Content className="flex flex-col gap-2 p-3 lg:flex-row"><label className="relative flex-1"><Search className="absolute top-1/2 left-3 -translate-y-1/2 text-slate-600" size={14} /><input value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Search key, project, model, or creator..." className="h-10 w-full rounded-xl border border-veil/8 bg-well/20 pr-3 pl-9 text-xs text-slate-200 outline-none focus:border-brand-400/40" /></label><select value={status} onChange={(event) => setStatus(event.target.value as StatusFilter)} className="h-10 rounded-xl border border-veil/8 bg-panel px-3 text-xs text-slate-300 outline-none"><option value="all">All statuses</option><option value="active">Active</option><option value="expired">Expired</option><option value="revoked">Revoked</option></select></Card.Content></Card>

      <section className={`grid min-w-0 gap-4 ${selected ? "2xl:grid-cols-[minmax(0,1fr)_380px]" : "grid-cols-1"}`}>
        <Card className="glass-panel min-w-0 overflow-hidden px-0 py-0"><Card.Header className="border-b border-veil/[0.055] p-4"><Card.Title className="text-sm font-medium text-slate-100">Credential registry</Card.Title><Card.Description className="mt-1 text-xs text-slate-600">{filtered.length} visible keys · secrets are never stored in this table</Card.Description></Card.Header><Card.Content className="p-0"><Table className="rounded-none border-0 bg-transparent"><Table.ScrollContainer><Table.Content aria-label="API key registry" className="min-w-[1020px]"><Table.Header>{[["key", "Key"], ["status", "Status"], ["project", "Project"], ["models", "Model access"], ["limits", "Limits"], ["spend", "Spend"], ["activity", "Last used"], ["open", ""]].map(([id, label]) => <Table.Column key={id} id={id} isRowHeader={id === "key"} className={`bg-veil/[0.018] text-[10px] font-medium tracking-wide text-slate-600 uppercase ${["limits", "spend"].includes(id) ? "text-right" : ""}`}>{label}</Table.Column>)}</Table.Header><Table.Body>{filtered.map((key) => <Table.Row key={key.id} id={key.id} onClick={() => setSelectedId(key.id)} className={`cursor-pointer border-t border-veil/[0.045] transition hover:bg-veil/[0.03] ${selectedId === key.id ? "bg-brand-400/[0.055]" : ""}`}><Table.Cell><p className="max-w-56 truncate text-xs font-medium text-slate-200">{key.name}</p><p className="mt-0.5 font-mono text-[10px] text-slate-600">{key.prefix}••••••••</p></Table.Cell><Table.Cell><KeyStatusBadge status={key.status} /></Table.Cell><Table.Cell><p className="max-w-44 truncate text-xs text-slate-300">{key.project}</p><p className="text-[10px] text-slate-600">{organizations.find((item) => item.id === key.organizationId)?.name ?? key.createdBy}</p></Table.Cell><Table.Cell><p className="max-w-44 truncate text-xs text-slate-300">{key.models.join(", ")}</p><p className="text-[10px] text-slate-600">{key.models.length} allowed</p></Table.Cell><Table.Cell className="text-right"><p className="font-mono text-[11px] text-slate-300">{key.rpm.toLocaleString()} RPM</p><p className="font-mono text-[10px] text-slate-600">{key.tpm.toLocaleString()} TPM</p></Table.Cell><Table.Cell className="text-right font-mono text-[11px] text-slate-300">${key.spendUsd.toFixed(2)}</Table.Cell><Table.Cell><p className="text-[11px] text-slate-400">{key.lastUsedAt ? new Intl.DateTimeFormat("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false }).format(new Date(key.lastUsedAt)) : "Never"}</p><p className="text-[10px] text-slate-600">Expires {key.expiresAt?.slice(0, 10) ?? "never"}</p></Table.Cell><Table.Cell><ChevronRight className="ml-auto text-slate-700" size={14} /></Table.Cell></Table.Row>)}</Table.Body></Table.Content></Table.ScrollContainer></Table></Card.Content></Card>

        {selected && <aside className="glass-panel sticky top-[76px] max-h-[calc(100vh-100px)] overflow-y-auto"><div className="border-b border-veil/[0.06] p-5"><div className="flex items-center justify-between"><span className="rounded-xl bg-brand-400/10 p-2 text-brand-300"><KeyRound size={17} /></span><KeyStatusBadge status={selected.status} /></div><h2 className="mt-4 text-base font-semibold text-heading">{selected.name}</h2><p className="mt-1 font-mono text-[10px] text-slate-600">{selected.prefix}••••••••••••</p></div><div className="space-y-5 p-5"><div className="grid grid-cols-2 gap-2">{[["RPM", selected.rpm.toLocaleString()], ["TPM", selected.tpm.toLocaleString()], ["Spend", `$${selected.spendUsd.toFixed(2)}`], ["Models", selected.models.length]].map(([label, value]) => <div key={label} className="rounded-xl border border-veil/[0.055] bg-veil/[0.018] p-3"><p className="text-[9px] tracking-wider text-slate-600 uppercase">{label}</p><p className="mt-1.5 text-sm font-medium text-slate-200">{value}</p></div>)}</div><section><p className="mb-2 text-[10px] font-medium tracking-wider text-slate-500 uppercase">Allowed models</p><div className="flex flex-wrap gap-1.5">{selected.models.map((model) => <span key={model} className="rounded-lg bg-veil/[0.035] px-2 py-1.5 font-mono text-[10px] text-slate-300 ring-1 ring-inset ring-veil/[0.06]">{model}</span>)}</div></section><dl className="space-y-3 text-[11px]">{[["Project", selected.project], ["Created by", selected.createdBy], ["Created", selected.createdAt], ["Expires", selected.expiresAt?.slice(0, 10) ?? "Never"]].map(([label, value]) => <div key={label} className="flex justify-between gap-4"><dt className="text-slate-600">{label}</dt><dd className="truncate text-slate-300">{value}</dd></div>)}</dl>{selected.status === "active" ? canManage && <Button onPress={revokeSelected} variant="tertiary" className="h-9 w-full gap-2 border border-rose-400/15 bg-rose-400/[0.045] text-xs text-rose-300"><ShieldX size={13} /> Revoke key</Button> : <div className="rounded-xl border border-veil/[0.055] bg-veil/[0.018] p-3 text-center text-[11px] text-slate-500">This credential can no longer authenticate gateway requests.</div>}</div></aside>}
      </section>

      {createOpen && <CreateKeyDialog organizations={organizations} onClose={() => setCreateOpen(false)} onCreated={created} />}
      {newSecret && <SecretDialog secret={newSecret} onClose={() => setNewSecret(null)} />}
    </div>
  );
}
