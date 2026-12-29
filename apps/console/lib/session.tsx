"use client";

import { createContext, useContext, type ReactNode } from "react";

import type { Permission, Session } from "@/types/identity";

const SessionContext = createContext<Session | null>(null);

export function SessionProvider({ session, children }: { session: Session; children: ReactNode }) {
  return <SessionContext value={session}>{children}</SessionContext>;
}

export function useSession() {
  const session = useContext(SessionContext);
  if (!session) throw new Error("useSession needs a SessionProvider");
  return session;
}

/** Hides what the API would refuse anyway. The API makes the decision. */
export function useCan(permission: Permission) {
  return useSession().permissions.includes(permission);
}
