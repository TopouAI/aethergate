"use client";

import { Button } from "@heroui/react";
import { Copy, Plus, ShieldCheck, UserCheck, Users, UserX } from "lucide-react";
import { useEffect, useMemo, useState, type FormEvent } from "react";

import { Dialog, Field, inputClass, MetricGrid, PageHeader, SearchBar, selectClass, StateBadge, type APIState } from "@/components/foundation/resource-ui";
import { changeUser, ControlPlaneError, createUser, listOrganizations, listUsers, resetUserPassword, setUserRole } from "@/lib/control-plane";
import { useCan, useSession } from "@/lib/session";
import type { Organization } from "@/types/enterprise";
import { roleNames, type Role, type UserAccount } from "@/types/identity";

const staffRoles: Role[] = ["platform_admin", "finance"];
const customerRoles: Role[] = ["customer_admin", "customer_member"];

const day = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false, timeZone: "Asia/Shanghai" });

function message(failure: unknown) {
  return failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.";
}

function PasswordLink({ email, token, onClose }: { email: string; token: string; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  const link = `${window.location.origin}/set-password#${token}`;
  return (
    <Dialog title="Password link" description={`Send this link to ${email} yourself. It works once and expires in 72 hours. It is not shown again.`} submitLabel="Done" canSubmit onClose={onClose} onSubmit={(event) => { event.preventDefault(); onClose(); }}>
      <p className="rounded-xl border border-veil/8 bg-well/20 p-3 font-mono text-xs break-all text-slate-200">{link}</p>
      <Button variant="tertiary" className="h-9 gap-2 border border-veil/8 text-xs text-slate-300" onPress={() => void navigator.clipboard.writeText(link).then(() => setCopied(true))}><Copy size={13} /> {copied ? "Copied" : "Copy link"}</Button>
    </Dialog>
  );
}

export function MembersPage() {
  const { user: me } = useSession();
  const staff = useCan("platform.manage");
  const [items, setItems] = useState<UserAccount[]>([]);
  const [organizations, setOrganizations] = useState<Organization[]>([]);
  const [query, setQuery] = useState("");
  const [apiState, setAPIState] = useState<APIState>("connecting");
  const [error, setError] = useState("");
  const [dialogOpen, setDialogOpen] = useState(false);
  const [draft, setDraft] = useState({ email: "", displayName: "", role: "customer_member" as Role, organizationId: "" });
  const [link, setLink] = useState<{ email: string; token: string } | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    Promise.all([listUsers(controller.signal), staff ? listOrganizations({}, controller.signal) : null])
      .then(([users, customers]) => { setItems(users.data); setOrganizations(customers?.data ?? []); setAPIState("connected"); })
      .catch((failure: unknown) => { if (!controller.signal.aborted) { setError(message(failure)); setAPIState("connected"); } });
    return () => controller.abort();
  }, [staff]);

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase();
    return items.filter((item) => !needle || [item.displayName, item.email, item.organizationName, roleNames[item.role]].some((value) => value.toLowerCase().includes(needle)));
  }, [items, query]);
  const needsOrganization = staff && customerRoles.includes(draft.role);

  function replace(user: UserAccount) {
    setItems((current) => current.map((item) => item.id === user.id ? user : item));
  }

  async function act(action: () => Promise<void>) {
    setError("");
    setAPIState("saving");
    try { await action(); } catch (failure) { setError(message(failure)); }
    setAPIState("connected");
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    await act(async () => {
      const { data, passwordToken } = await createUser({ ...draft, organizationId: needsOrganization ? draft.organizationId : "" });
      setItems((current) => [data, ...current]);
      setDraft({ email: "", displayName: "", role: "customer_member", organizationId: "" });
      setDialogOpen(false);
      setLink({ email: data.email, token: passwordToken });
    });
  }

  function confirmed(question: string, action: () => Promise<void>) {
    if (window.confirm(question)) void act(action);
  }

  const actionClass = "text-[11px] text-brand-300 hover:text-brand-200 disabled:opacity-40";
  return (
    <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
      <PageHeader eyebrow="Identity & access" title="Members" icon={Users} apiState={apiState}
        description={staff ? "Every person who can sign in: your own staff and your customers' people." : `People at ${me.organizationName} who can sign in.`}
        action={<Button onPress={() => { setError(""); setDialogOpen(true); }} className="h-9 gap-2 bg-brand-500 px-3 text-xs text-white"><Plus size={14} /> Add member</Button>} />
      <MetricGrid items={[
        { label: "Members", value: String(items.length), hint: staff ? "All organizations" : "Your organization", icon: Users },
        { label: "Active", value: String(items.filter((item) => item.status === "active").length), hint: "Have set a password", icon: UserCheck },
        { label: "Second step on", value: String(items.filter((item) => item.mfa).length), hint: "Authenticator app", icon: ShieldCheck },
        { label: "Disabled", value: String(items.filter((item) => item.status === "disabled").length), hint: "Cannot sign in", icon: UserX },
      ]} />
      <SearchBar value={query} onChange={setQuery} placeholder="Search name, e-mail, organization or role..." />
      {error && !dialogOpen && <p role="alert" className="rounded-xl border border-rose-400/20 bg-rose-400/10 px-4 py-3 text-xs text-rose-200">{error}</p>}
      <section className="glass-panel min-w-0 overflow-x-auto rounded-2xl">
        <table aria-label="Members" className="w-full text-left text-xs whitespace-nowrap text-slate-300">
          <thead><tr className="text-[11px] text-slate-500 [&_th]:px-4 [&_th]:py-3 [&_th]:font-medium"><th>Member</th>{staff && <th>Organization</th>}<th>Role</th><th>Status</th><th>Second step</th><th>Last sign-in</th><th>Actions</th></tr></thead>
          <tbody className="[&_td]:px-4 [&_td]:py-3 [&_tr]:border-t [&_tr]:border-veil/6">
            {filtered.map((item) => {
              const self = item.id === me.id;
              return (
                <tr key={item.id}>
                  <td><p className="font-medium text-slate-100">{item.displayName}{self && " (you)"}</p><p className="mt-0.5 text-[11px] text-slate-500">{item.email}</p></td>
                  {staff && <td>{item.organizationName || "Staff"}</td>}
                  <td>
                    {self ? roleNames[item.role] : (
                      <select aria-label={`Role of ${item.email}`} value={item.role} className="rounded-lg border border-veil/8 bg-panel px-2 py-1 text-xs"
                        onChange={(event) => { const role = event.target.value as Role; confirmed(`Make ${item.email} a ${roleNames[role].toLowerCase()}? They must sign in again.`, async () => replace((await setUserRole(item.id, role)).data)); }}>
                        {(item.organizationId ? customerRoles : staffRoles).map((role) => <option key={role} value={role}>{roleNames[role]}</option>)}
                      </select>
                    )}
                  </td>
                  <td><StateBadge value={item.status} /></td>
                  <td>{item.mfa ? "On" : item.role === "customer_member" ? "Not needed" : "At next sign-in"}</td>
                  <td>{item.lastLoginAt ? day.format(new Date(item.lastLoginAt)) : "Never"}</td>
                  <td>
                    {self ? "—" : (
                      <div className="flex gap-3">
                        {item.status !== "disabled" && <button type="button" className={actionClass} onClick={() => confirmed(`Create a new password link for ${item.email}? The current password stops working now.`, async () => { const { data, passwordToken } = await resetUserPassword(item.id); replace(data); setLink({ email: data.email, token: passwordToken }); })}>New password link</button>}
                        {item.mfa && <button type="button" className={actionClass} onClick={() => confirmed(`Remove the authenticator of ${item.email}? Do this only if they lost their phone.`, async () => replace((await changeUser(item.id, "reset-mfa")).data))}>Reset second step</button>}
                        {item.status === "disabled"
                          ? <button type="button" className={actionClass} onClick={() => void act(async () => replace((await changeUser(item.id, "enable")).data))}>Enable</button>
                          : <button type="button" className="text-[11px] text-rose-300 hover:text-rose-200" onClick={() => confirmed(`Disable ${item.email}? They are signed out at once.`, async () => replace((await changeUser(item.id, "disable")).data))}>Disable</button>}
                      </div>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        {filtered.length === 0 && <p className="p-8 text-center text-xs text-slate-500">{apiState === "connecting" ? "Loading..." : "No members found."}</p>}
      </section>
      {dialogOpen && (
        <Dialog title="Add member" description="You get a one-time link to send to this person." submitLabel="Create account" canSubmit={draft.email.includes("@") && (!needsOrganization || Boolean(draft.organizationId))} onClose={() => setDialogOpen(false)} onSubmit={submit}>
          <Field label="E-mail"><input autoFocus type="email" value={draft.email} onChange={(event) => setDraft({ ...draft, email: event.target.value })} placeholder="name@company.com" className={inputClass} /></Field>
          <Field label="Name (optional)"><input value={draft.displayName} maxLength={100} onChange={(event) => setDraft({ ...draft, displayName: event.target.value })} className={inputClass} /></Field>
          <Field label="Role"><select value={draft.role} onChange={(event) => setDraft({ ...draft, role: event.target.value as Role })} className={selectClass}>{(staff ? [...customerRoles, ...staffRoles] : customerRoles).map((role) => <option key={role} value={role}>{roleNames[role]}</option>)}</select></Field>
          {needsOrganization && <Field label="Organization"><select value={draft.organizationId} onChange={(event) => setDraft({ ...draft, organizationId: event.target.value })} className={selectClass}><option value="">Choose a customer</option>{organizations.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}</select></Field>}
          {error && <p role="alert" className="text-xs text-rose-300">{error}</p>}
        </Dialog>
      )}
      {link && <PasswordLink email={link.email} token={link.token} onClose={() => setLink(null)} />}
    </div>
  );
}
