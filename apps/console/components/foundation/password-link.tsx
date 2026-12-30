"use client";

import { Button } from "@heroui/react";
import { Copy } from "lucide-react";
import { useState } from "react";

import { Dialog } from "@/components/foundation/resource-ui";

/** Shows a new one-time link. There is no e-mail yet, so people pass it on. */
export function PasswordLink({ email, token, onClose }: { email: string; token: string; onClose: () => void }) {
  const [copied, setCopied] = useState(false);
  const link = `${window.location.origin}/set-password#${token}`;
  return (
    <Dialog title="Password link" description={`Send this link to ${email} yourself. It works once and expires in 72 hours. It is not shown again.`} submitLabel="Done" canSubmit onClose={onClose} onSubmit={(event) => { event.preventDefault(); onClose(); }}>
      <p className="rounded-xl border border-veil/8 bg-well/20 p-3 font-mono text-xs break-all text-slate-200">{link}</p>
      <Button variant="tertiary" className="h-9 gap-2 border border-veil/8 text-xs text-slate-300" onPress={() => void navigator.clipboard.writeText(link).then(() => setCopied(true))}><Copy size={13} /> {copied ? "Copied" : "Copy link"}</Button>
    </Dialog>
  );
}
