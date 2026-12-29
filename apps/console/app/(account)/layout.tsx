import { Sparkles } from "lucide-react";
import type { ReactNode } from "react";

export default function AccountLayout({ children }: Readonly<{ children: ReactNode }>) {
  return (
    <main className="surface-grid flex min-h-screen flex-col items-center justify-center gap-6 p-4">
      <div className="flex items-center gap-3">
        <span className="flex size-9 items-center justify-center rounded-xl bg-brand-gradient shadow-brand"><Sparkles size={18} className="text-white" /></span>
        <span className="text-lg font-semibold text-heading">AetherGate</span>
      </div>
      <div className="glass-panel w-full max-w-sm rounded-2xl p-6">{children}</div>
    </main>
  );
}
