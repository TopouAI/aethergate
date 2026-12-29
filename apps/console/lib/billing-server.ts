import "server-only";

import { fetchAsUser } from "@/lib/session-server";
import type { BillingSnapshot, GatewayRequest, LedgerAccount, LedgerEntry, ModelPrice } from "@/types/billing";

async function read<T>(path: string): Promise<T[] | null> {
  const response = await fetchAsUser(`/billing/${path}`);
  if (response.status === 403) return null; // this role may not see it
  if (!response.ok) throw new Error(`billing API answered ${response.status}`);
  return ((await response.json()) as { data: T[] }).data ?? [];
}

/** Read-only. The API returns only what the signed-in person may see. */
export async function loadBilling(): Promise<BillingSnapshot> {
  try {
    const [accounts, entries, requests, prices] = await Promise.all([
      read<LedgerAccount>("accounts"),
      read<LedgerEntry>("entries?limit=50"),
      read<GatewayRequest>("requests?limit=50"),
      read<ModelPrice>("prices"),
    ]);
    return { state: "ready", accounts, entries, requests: requests ?? [], prices: prices ?? [] };
  } catch (error) {
    console.error("billing unavailable", error instanceof Error ? error.message : "unknown");
    return { state: "unavailable" };
  }
}
