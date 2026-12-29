import type { Metadata } from "next";
import { redirect } from "next/navigation";

import { LoginForm } from "@/components/account/login-form";
import { loadSession } from "@/lib/session-server";

export const metadata: Metadata = { title: "Sign in" };

export default async function Page() {
  const session = await loadSession();
  if (session?.stage === "full") redirect("/");
  return <LoginForm initialStage={session?.stage ?? "password"} />;
}
