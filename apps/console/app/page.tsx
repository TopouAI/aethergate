import { redirect } from "next/navigation";

import { loadSession } from "@/lib/session-server";

export default async function HomePage() {
  const session = await loadSession();
  if (session?.stage !== "full") redirect("/login");
  redirect(session.permissions.includes("platform.manage") ? "/dashboard" : "/billing");
}
