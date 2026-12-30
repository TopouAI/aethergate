"use client";

import { Ellipsis, KeyRound, LogOut } from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { createPortal } from "react-dom";

import { Dialog, Field, inputClass } from "@/components/foundation/resource-ui";
import { ThemeToggle } from "@/components/theme-toggle";
import { changePassword, ControlPlaneError, logout } from "@/lib/control-plane";
import type { NavigationItem } from "@/lib/navigation";
import { useSession } from "@/lib/session";
import { roleNames } from "@/types/identity";

/** The "More" button and its panel: less used pages, theme, password and sign-out. */
export function AccountMenu({ collapsed, items, onNavigate }: { collapsed: boolean; items: NavigationItem[]; onNavigate: () => void }) {
  const { user } = useSession();
  const pathname = usePathname();
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [expanded, setExpanded] = useState(false);
  const [open, setOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const [values, setValues] = useState({ current: "", next: "", repeat: "" });

  useEffect(() => {
    if (!expanded) return;
    const onPointer = (event: PointerEvent) => { if (!root.current?.contains(event.target as Node)) setExpanded(false); };
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      setExpanded(false);
      trigger.current?.focus();
    };
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [expanded]);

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

  const row = "flex w-full items-center gap-3 rounded-lg px-2.5 py-2 text-left transition hover:bg-veil/5";
  const active = expanded || items.some((item) => item.href === pathname);
  const field = (name: keyof typeof values, label: string, autoComplete: string) => (
    <Field label={label}><input type="password" autoComplete={autoComplete} value={values[name]} onChange={(event) => setValues({ ...values, [name]: event.target.value })} className={inputClass} /></Field>
  );
  return (
    <>
      <div ref={root} className="relative">
        {expanded && (
          <div id="more-panel" className="absolute bottom-full left-0 mb-2 w-[224px] rounded-xl border border-veil/10 bg-panel p-1.5 text-[13px] text-slate-200 shadow-2xl">
            <div className="mb-1.5 border-b border-veil/8 px-2.5 pt-1.5 pb-2.5" title={user.email}>
              <p className="truncate font-medium text-heading">{user.displayName}</p>
              <p className="truncate text-[11px] text-slate-500">{roleNames[user.role]}</p>
            </div>
            {items.map(({ href, name, icon: Icon }) => (
              <Link key={href} href={href} aria-current={pathname === href ? "page" : undefined} className={`${row} ${pathname === href ? "text-brand-300" : ""}`} onClick={() => { setExpanded(false); onNavigate(); }}>
                <Icon size={16} /> {name}
              </Link>
            ))}
            {items.length > 0 && <div className="my-1.5 border-t border-veil/8" />}
            <ThemeToggle className={row} />
            <button type="button" className={row} onClick={() => { setNotice(""); setExpanded(false); setOpen(true); }}><KeyRound size={16} /> Change password</button>
            <button type="button" className={`${row} text-rose-400`} onClick={signOut}><LogOut size={16} /> Sign out</button>
          </div>
        )}
        <button ref={trigger} type="button" aria-label="More" aria-expanded={expanded} aria-controls="more-panel" title={collapsed ? "More" : undefined} onClick={() => setExpanded((value) => !value)}
          className={`flex w-full items-center gap-3 rounded-lg px-2.5 py-2 transition ${collapsed ? "justify-center" : ""} ${active ? "bg-veil/5 text-brand-300" : "text-slate-400 hover:bg-veil/[0.035] hover:text-slate-100"}`}>
          <Ellipsis size={16} className="shrink-0" />
          {!collapsed && <span className="text-[13px]">More</span>}
        </button>
      </div>
      {!open && notice && <p role="status" className="mt-2 text-[11px] leading-4 text-slate-400">{notice}</p>}
      {/* Outside the sidebar, whose blur would otherwise confine the dialog. */}
      {open && createPortal(
        <Dialog title="Change password" description="This signs you out in every other browser." submitLabel="Change password"
          canSubmit={Boolean(values.current) && values.next.length >= 12 && values.next === values.repeat} onClose={() => setOpen(false)} onSubmit={submit}>
          {field("current", "Current password", "current-password")}
          {field("next", "New password (at least 12 characters)", "new-password")}
          {field("repeat", "Repeat the new password", "new-password")}
          {notice && <p role="alert" className="text-xs text-rose-300">{notice}</p>}
        </Dialog>,
        document.body,
      )}
    </>
  );
}
