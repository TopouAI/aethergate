"use client";

import { Button } from "@heroui/react";
import { CheckCircle2, Copy, ShieldCheck } from "lucide-react";
import { useState } from "react";

export type NewKey = { name: string; secret: string; edgeUrl: string };

/** Shows a new key once, with the address that it works for. */
export function KeySecret({ item, onClose }: { item: NewKey; onClose: () => void }) {
  const [copied, setCopied] = useState("");
  const lines = [...(item.edgeUrl ? [["Base URL", `${item.edgeUrl}/v1`]] : []), ["API key", item.secret]];
  const settings = [...(item.edgeUrl ? [`OPENAI_BASE_URL=${item.edgeUrl}/v1`] : []), `OPENAI_API_KEY=${item.secret}`].join("\n");

  function copyButton(label: string, text: string, look: string) {
    return <Button onPress={() => void navigator.clipboard.writeText(text).then(() => setCopied(label))} variant="tertiary" className={`h-9 flex-1 gap-2 text-xs ${look}`}>{copied === label ? <CheckCircle2 size={13} /> : <Copy size={13} />} {copied === label ? "Copied" : label}</Button>;
  }

  return (
    <div className="fixed inset-0 z-[60] flex items-center justify-center bg-scrim/85 p-4 backdrop-blur-sm" role="dialog" aria-modal="true" aria-label="New API key">
      <div className="w-full max-w-lg rounded-2xl border border-emerald-400/15 bg-panel p-6 text-center shadow-2xl shadow-black/60">
        <span className="mx-auto flex size-11 items-center justify-center rounded-full bg-emerald-400/10 text-emerald-300 ring-1 ring-inset ring-emerald-400/20"><ShieldCheck size={20} /></span>
        <h2 className="mt-4 text-base font-semibold text-heading">{item.name}</h2>
        <p className="mt-2 text-xs leading-5 text-slate-500">Copy this now and give it to the developer over a private channel. It is not shown again.</p>
        <dl className="mt-5 space-y-3 rounded-xl border border-veil/8 bg-well/30 p-4 text-left">
          {lines.map(([label, value]) => <div key={label}><dt className="text-[10px] text-slate-500">{label}</dt><dd className="mt-0.5 font-mono text-xs leading-5 break-all text-slate-200">{value}</dd></div>)}
        </dl>
        <div className="mt-4 flex gap-2">
          {copyButton("Copy key", item.secret, "bg-brand-500 text-white")}
          {copyButton("Copy as .env", settings, "border border-veil/8 text-slate-300")}
        </div>
        <Button onPress={onClose} variant="tertiary" className="mt-2 h-9 w-full border border-veil/8 bg-veil/[0.025] text-xs text-slate-300">I saved it</Button>
      </div>
    </div>
  );
}
