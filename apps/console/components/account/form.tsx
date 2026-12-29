"use client";

import type { InputHTMLAttributes, ReactNode } from "react";

export function TextField({ label, ...input }: { label: string } & InputHTMLAttributes<HTMLInputElement>) {
  return (
    <label className="block">
      <span className="mb-1.5 block text-xs font-medium text-slate-400">{label}</span>
      <input {...input} required className="h-10 w-full rounded-xl border border-veil/10 bg-well/20 px-3 text-sm text-slate-100 outline-none focus:border-brand-400/60 focus:ring-2 focus:ring-brand-400/20" />
    </label>
  );
}

export function SubmitButton({ busy, children }: { busy: boolean; children: ReactNode }) {
  return <button type="submit" disabled={busy} className="h-10 w-full rounded-xl bg-brand-500 text-white transition hover:bg-brand-600 disabled:opacity-60"><span className="text-sm font-medium">{children}</span></button>;
}

export function FormError({ message }: { message: string }) {
  return <p role="alert" className="min-h-5 text-xs leading-5 text-rose-300">{message}</p>;
}
