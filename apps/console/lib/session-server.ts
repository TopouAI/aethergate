import "server-only";

import { cookies } from "next/headers";

import { API_URL } from "@/lib/api-url";
import type { Session } from "@/types/identity";

/** Calls the API as the signed-in person, never with a shared token. */
export async function fetchAsUser(path: string) {
  const cookie = (await cookies()).toString();
  return fetch(`${API_URL}${path}`, { cache: "no-store", headers: cookie ? { Cookie: cookie } : {}, signal: AbortSignal.timeout(8000) });
}

/** Null means signed out. An unreachable API throws, so it is never mistaken for that. */
export async function loadSession(): Promise<Session | null> {
  const response = await fetchAsUser("/auth/me");
  if (response.status === 401) return null;
  if (!response.ok) throw new Error(`session check answered ${response.status}`);
  return ((await response.json()) as { data: Session }).data;
}
