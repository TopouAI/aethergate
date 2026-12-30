"use client";

import { Button } from "@heroui/react";
import { KeyRound, Link2, ShieldQuestion, SquareTerminal } from "lucide-react";
import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from "react";

import { KeySecret, type NewKey } from "@/components/enterprise/key-secret";
import { PasswordLink } from "@/components/foundation/password-link";
import { Dialog, EmptyState, Field, inputClass, PageHeader, selectClass, StateBadge, type APIState } from "@/components/foundation/resource-ui";
import { collectAPIKeySecret, connectAgent, ControlPlaneError, decideAgentRequest, listAgentActivity, listAgentRequests, listAgents, listAPIKeys,
  listOrganizations, listUsers, lookUpAgent, resetUserPassword, revokeAgent } from "@/lib/control-plane";
import { useCan, useSession } from "@/lib/session";
import type { AgentActivity, AgentLogin, AgentRequest, AgentTool } from "@/types/agent";
import type { APIKeyRecord, Organization } from "@/types/enterprise";
import { roleNames, type UserAccount } from "@/types/identity";

const time = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false, timeZone: "Asia/Shanghai" });
const at = (value: string) => time.format(new Date(value));

const refreshEvery = 10_000;

type Data = { requests: AgentRequest[]; tools: AgentTool[]; activity: AgentActivity[]; keys: APIKeyRecord[]; people: UserAccount[]; organizations: Organization[] };

function message(failure: unknown) {
  return failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.";
}

function Section({ title, hint, children }: { title: string; hint: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="glass-panel min-w-0 overflow-hidden rounded-2xl">
      <header className="border-b border-veil/[0.06] px-5 py-4"><h2 className="text-sm font-medium text-slate-100">{title}</h2><p className="mt-1 text-xs text-slate-500">{hint}</p></header>
      {children}
    </section>
  );
}

/** One thing that waits for a person. */
function Task({ icon: Icon, title, details, children }: { icon: typeof KeyRound; title: string; details: ReactNode; children: ReactNode }) {
  return (
    <li className="flex flex-col gap-3 px-5 py-4 lg:flex-row lg:items-start">
      <span className="w-fit rounded-lg bg-brand-400/8 p-2 text-brand-300 ring-1 ring-brand-400/12 ring-inset"><Icon size={15} /></span>
      <div className="min-w-0 flex-1"><p className="text-sm break-words text-slate-100">{title}</p><div className="mt-1 space-y-1 text-xs leading-5 break-words text-slate-500">{details}</div></div>
      <div className="flex shrink-0 gap-2">{children}</div>
    </li>
  );
}

const mainButton = "h-9 bg-brand-500 px-4 text-xs text-white";
const quietButton = "h-9 border border-veil/8 bg-veil/[0.025] px-4 text-xs text-slate-300";

function ConnectAI({ organizations, onConnected }: { organizations: Organization[]; onConnected: () => void }) {
  const { user: me } = useSession();
  const [code, setCode] = useState("");
  const [login, setLogin] = useState<AgentLogin | null>(null);
  const [organizationId, setOrganizationId] = useState("");
  const [days, setDays] = useState(7);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function act(action: () => Promise<void>) {
    setError("");
    setBusy(true);
    try { await action(); } catch (failure) { setError(message(failure)); }
    setBusy(false);
  }

  function find(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void act(async () => setLogin((await lookUpAgent(code)).data));
  }

  function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void act(async () => {
      await connectAgent({ code, organizationId, days });
      setLogin(null);
      setCode("");
      onConnected();
    });
  }

  return (
    <Section title="Connect an AI" hint="Run “aethergate login”, or ask your AI to, and enter the code that it shows.">
      <form onSubmit={find} className="flex flex-col gap-3 p-5 sm:flex-row sm:items-center">
        <input aria-label="Code" value={code} onChange={(event) => setCode(event.target.value.toUpperCase())} placeholder="BCDF-GHJK" autoComplete="off" spellCheck={false} maxLength={20} className={`${inputClass} font-mono text-sm tracking-[0.2em] sm:max-w-56`} />
        <Button type="submit" isDisabled={busy || code.replace(/[\s-]/g, "").length !== 8} className={mainButton}>Continue</Button>
        {error && !login && <p role="alert" className="text-xs text-rose-300">{error}</p>}
      </form>
      {login && (
        <Dialog title={`Connect ${login.name}?`} description={`It asked at ${at(login.createdAt)} from ${login.requestedFrom || "an unknown address"}.`} submitLabel="Connect" canSubmit={!busy} onClose={() => { setLogin(null); setError(""); }} onSubmit={connect}>
          <p className="rounded-xl border border-amber-400/20 bg-amber-400/10 p-3 text-xs leading-5 text-amber-200">Continue only if you started this login yourself. If somebody sent you the code, cancel: they would get access to your company.</p>
          <Field label="Company">
            {me.organizationId
              ? <p className="text-sm text-slate-200">{me.organizationName}</p>
              : <select value={organizationId} onChange={(event) => setOrganizationId(event.target.value)} className={selectClass}><option value="">A new company that the AI creates</option>{organizations.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}</select>}
          </Field>
          <Field label="Ends after"><select value={days} onChange={(event) => setDays(Number(event.target.value))} className={selectClass}>{[1, 7, 30, 90].map((value) => <option key={value} value={value}>{value === 1 ? "1 day" : `${value} days`}</option>)}</select></Field>
          <p className="text-xs leading-5 text-slate-500">It may read this company’s data and add projects, keys and people. Top-ups, prices, revoking and disabling wait for a person. It never sees passwords.</p>
          {error && <p role="alert" className="text-xs text-rose-300">{error}</p>}
        </Dialog>
      )}
    </Section>
  );
}

export function AIAccessPage() {
  const { user: me } = useSession();
  const staff = !me.organizationId;
  // Finance decides on requests and sees nothing else here.
  const manages = useCan("agents.manage");
  const [data, setData] = useState<Data | null>(null);
  const [apiState, setAPIState] = useState<APIState>("connecting");
  const [error, setError] = useState("");
  const [loadError, setLoadError] = useState("");
  const [newKey, setNewKey] = useState<NewKey | null>(null);
  const [link, setLink] = useState<{ email: string; token: string } | null>(null);

  const load = useCallback(async (signal?: AbortSignal) => {
    const none = { data: [] };
    try {
      const [requests, tools, activity, keys, people, organizations] = await Promise.all([
        listAgentRequests(signal), manages ? listAgents(signal) : none, manages ? listAgentActivity(signal) : none,
        manages ? listAPIKeys({ status: "active" }, signal) : none, manages ? listUsers(signal) : none, manages && staff ? listOrganizations({}, signal) : none]);
      setData({ requests: requests.data, tools: tools.data, activity: activity.data, organizations: organizations.data,
        keys: keys.data.filter((key) => key.secretIssued === false), people: people.data.filter((person) => person.needsLink) });
      setLoadError("");
    } catch (failure) {
      if (!signal?.aborted) setLoadError(message(failure));
    }
    if (!signal?.aborted) setAPIState("connected");
  }, [manages, staff]);

  useEffect(() => {
    const controller = new AbortController();
    const refresh = () => { if (!document.hidden) void load(controller.signal); };
    refresh();
    const timer = window.setInterval(refresh, refreshEvery);
    window.addEventListener("focus", refresh);
    return () => { controller.abort(); window.clearInterval(timer); window.removeEventListener("focus", refresh); };
  }, [load]);

  async function act(question: string, action: () => Promise<void>) {
    if (question && !window.confirm(question)) return;
    setError("");
    setAPIState("saving");
    let failed = "";
    try { await action(); } catch (failure) { failed = message(failure); }
    await load();
    setError(failed);
  }

  function decide(item: AgentRequest, decision: "approve" | "reject") {
    void act(decision === "approve" ? `${item.summary}\n\nApprove this?` : "", async () => {
      const { data: decided } = await decideAgentRequest(item.id, decision);
      if (decided.status === "failed") throw new ControlPlaneError(409, "failed", `It was approved but did not work: ${decided.result}`);
    });
  }

  const company = (id: string | undefined) => data?.organizations.find((item) => item.id === id)?.name ?? "";
  const waiting = data?.requests.filter((item) => item.status === "pending") ?? [];
  const decided = data?.requests.filter((item) => item.status !== "pending").slice(0, 10) ?? [];
  const nothing = waiting.length + (data?.keys.length ?? 0) + (data?.people.length ?? 0) === 0;

  return (
    <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
      <PageHeader eyebrow="AI access" title="AI access" icon={SquareTerminal} apiState={apiState} action={null}
        description="AI tools such as Claude Code can do the work here for you. Each one belongs to one company and ends by itself. Anything risky waits for your approval." />
      {(error || loadError) && <p role="alert" className="rounded-xl border border-rose-400/20 bg-rose-400/10 px-4 py-3 text-xs text-rose-200">{error || loadError}</p>}
      {manages && <ConnectAI organizations={data?.organizations ?? []} onConnected={() => void load()} />}

      <Section title="Waiting for you" hint={manages ? "Changes that an AI asks for, and secrets that it must not see." : "Changes that an AI asks for."}>
        {nothing ? <EmptyState message={data ? "Nothing is waiting." : "Loading..."} /> : (
          <ul className="divide-y divide-veil/6">
            {waiting.map((item) => (
              <Task key={item.id} icon={ShieldQuestion} title={item.summary} details={<>
                <p>{item.agentName}{staff && ` for ${item.organizationName}`}, {at(item.createdAt)}. Expires {at(item.expiresAt)}.</p>
                <p>Reason given by the AI: <q className="text-slate-300">{item.reason}</q></p>
                <details><summary className="cursor-pointer text-brand-300">Exact request</summary><pre className="mt-1 overflow-x-auto rounded-lg bg-well/20 p-3 font-mono text-[11px] whitespace-pre-wrap text-slate-300">{`${item.method} ${item.path}\n${item.body}`}</pre></details>
              </>}>
                <Button isDisabled={apiState === "saving"} onPress={() => decide(item, "approve")} className={mainButton}>Approve</Button>
                <Button isDisabled={apiState === "saving"} onPress={() => decide(item, "reject")} variant="tertiary" className={quietButton}>Reject</Button>
              </Task>
            ))}
            {data?.keys.map((item) => (
              <Task key={item.id} icon={KeyRound} title={`New key “${item.name}”`} details={<p>{[company(item.organizationId), `project ${item.project}`, item.models.join(", ")].filter(Boolean).join(" · ")}. It works as soon as you get it.</p>}>
                <Button onPress={() => void act(`Show the key “${item.name}” now? It is shown only once.`, async () => { const { data: key, secret, meta } = await collectAPIKeySecret(item.id); setNewKey({ name: key.name, secret, edgeUrl: meta.edgeUrl }); })} className={mainButton}>Get key</Button>
              </Task>
            ))}
            {data?.people.map((item) => (
              <Task key={item.id} icon={Link2} title={`${item.email} cannot sign in yet`} details={<p>{[item.organizationName, item.displayName, roleNames[item.role]].filter(Boolean).join(" · ")}. Create a password link and send it to them yourself.</p>}>
                <Button onPress={() => void act("", async () => { const { passwordToken } = await resetUserPassword(item.id); setLink({ email: item.email, token: passwordToken }); })} className={mainButton}>Create link</Button>
              </Task>
            ))}
          </ul>
        )}
      </Section>

      {decided.length > 0 && (
        <Section title="Decided" hint="The latest requests.">
          <ul className="divide-y divide-veil/6">
            {decided.map((item) => (
              <li key={item.id} className="flex items-start gap-3 px-5 py-3 text-xs">
                <span className="w-16 shrink-0"><StateBadge value={item.status} /></span>
                <div className="min-w-0"><p className="break-words text-slate-300">{item.summary}</p><p className="mt-0.5 break-words text-slate-500">{[item.decidedAt && at(item.decidedAt), item.decidedBy, item.result].filter(Boolean).join(" · ")}</p></div>
              </li>
            ))}
          </ul>
        </Section>
      )}

      {manages && (
        <Section title="Connected AI tools" hint="An AI loses access at once when you disconnect it, or when the person who connected it does.">
          {data?.tools.length ? (
            <div className="overflow-x-auto">
              <table aria-label="Connected AI tools" className="w-full text-left text-xs whitespace-nowrap text-slate-300">
                <thead><tr className="text-[11px] text-slate-500 [&_th]:px-5 [&_th]:py-3 [&_th]:font-medium"><th>AI</th><th>Company</th><th>Connected by</th><th>Status</th><th>Last used</th><th>Ends</th><th>Actions</th></tr></thead>
                <tbody className="[&_td]:px-5 [&_td]:py-3 [&_tr]:border-t [&_tr]:border-veil/6">
                  {data.tools.map((item) => (
                    <tr key={item.id}>
                      <td className="font-medium text-slate-100">{item.name}</td><td>{item.organizationName || "None yet"}</td><td>{item.ownerEmail || "Your provider"}</td><td><StateBadge value={item.status} /></td>
                      <td>{item.lastUsedAt ? at(item.lastUsedAt) : "Never"}</td><td>{at(item.expiresAt)}</td>
                      <td>{item.status === "active" ? <button type="button" className="text-[11px] text-rose-300 hover:text-rose-200" onClick={() => void act(`Disconnect ${item.name}? Requests that it still waits for are rejected.`, async () => { await revokeAgent(item.id); })}>Disconnect</button> : "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : <EmptyState message={data ? "No AI is connected." : "Loading..."} />}
        </Section>
      )}

      {manages && (
        <Section title="Activity" hint="Every change that an AI made or asked for. The complete record is in the audit log.">
          {data?.activity.length ? (
            <ul className="max-h-96 divide-y divide-veil/6 overflow-y-auto">
              {data.activity.map((item) => (
                <li key={item.id} className="flex flex-col gap-1 px-5 py-3 text-xs sm:flex-row sm:gap-4">
                  <time dateTime={item.createdAt} className="shrink-0 text-slate-500 sm:w-32">{at(item.createdAt)}</time>
                  <div className="min-w-0">
                    <p className={`break-words ${item.outcome === "success" || item.decision === "rejected" ? "text-slate-300" : "text-rose-300"}`}>{item.summary}{item.decision && ` (${item.decision})`}</p>
                    <p className="mt-0.5 break-words text-slate-500">{[company(item.organizationId), item.actor || item.ai || "Your provider", item.error].filter(Boolean).join(" · ")}</p>
                  </div>
                </li>
              ))}
            </ul>
          ) : <EmptyState message={data ? "Nothing yet." : "Loading..."} />}
        </Section>
      )}

      {newKey && <KeySecret item={newKey} onClose={() => setNewKey(null)} />}
      {link && <PasswordLink email={link.email} token={link.token} onClose={() => setLink(null)} />}
    </div>
  );
}
