"use client";

import { KeyRound, LogOut } from "lucide-react";
import { useState, type FormEvent } from "react";

import { Dialog, Field, inputClass } from "@/components/foundation/resource-ui";
import { changePassword, ControlPlaneError, logout } from "@/lib/control-plane";
import { useSession } from "@/lib/session";
import { roleNames } from "@/types/identity";

export function AccountMenu({ collapsed }: { collapsed: boolean }) {
  const { user } = useSession();
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const [values, setValues] = useState({ current: "", next: "", repeat: "" });

  async function signOut() {
    try {
      await logout();
      window.location.assign("/login");
    } catch {
      setNotice("Sign-out failed. Try again.");
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    try {
      await changePassword(values.current, values.next);
      setValues({ current: "", next: "", repeat: "" });
      setOpen(false);
      setNotice("Password changed. Other browsers are signed out.");
    } catch (failure) {
      setNotice(failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.");
    }
  }

  const button = "rounded-lg p-2 text-slate-500 transition hover:bg-veil/5 hover:text-heading";
  const field = (name: keyof typeof values, label: string, autoComplete: string) => (
    <Field label={label}><input type="password" autoComplete={autoComplete} value={values[name]} onChange={(event) => setValues({ ...values, [name]: event.target.value })} className={inputClass} /></Field>
  );
  return (
    <>
      <div className={`flex items-center ${collapsed ? "flex-col gap-1" : "gap-2"}`}>
        <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-brand-600 text-xs font-semibold text-white uppercase ring-1 ring-veil/10">{user.displayName.slice(0, 1)}</div>
        {!collapsed && (
          <div className="min-w-0 flex-1" title={user.email}>
            <p className="truncate text-xs font-medium text-slate-200">{user.displayName}</p>
            <p className="truncate text-[10px] text-slate-500">{roleNames[user.role]}</p>
          </div>
        )}
        <button type="button" aria-label="Change password" title="Change password" className={button} onClick={() => { setNotice(""); setOpen(true); }}><KeyRound size={15} /></button>
        <button type="button" aria-label="Sign out" title="Sign out" className={button} onClick={signOut}><LogOut size={15} /></button>
      </div>
      {!open && notice && !collapsed && <p role="status" className="mt-2 text-[11px] leading-4 text-slate-400">{notice}</p>}
      {open && (
        <Dialog title="Change password" description="This signs you out in every other browser." submitLabel="Change password"
          canSubmit={Boolean(values.current) && values.next.length >= 12 && values.next === values.repeat} onClose={() => setOpen(false)} onSubmit={submit}>
          {field("current", "Current password", "current-password")}
          {field("next", "New password (at least 12 characters)", "new-password")}
          {field("repeat", "Repeat the new password", "new-password")}
          {notice && <p role="alert" className="text-xs text-rose-300">{notice}</p>}
        </Dialog>
      )}
    </>
  );
}
