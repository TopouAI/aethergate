import { redirect } from "next/navigation";
import type { ReactNode } from "react";

import { AppShell } from "@/components/app-shell";
import { SessionProvider } from "@/lib/session";
import { loadSession } from "@/lib/session-server";

export default async function PlatformLayout({ children }: Readonly<{ children: ReactNode }>) {
  const session = await loadSession();
  if (session?.stage !== "full") redirect("/login");
  return (
    <SessionProvider session={session}>
      <AppShell>{children}</AppShell>
    </SessionProvider>
  );
}
