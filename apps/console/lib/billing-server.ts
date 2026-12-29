import "server-only";

import type { BillingSnapshot, GatewayRequest, LedgerAccount, LedgerEntry, ModelPrice } from "@/types/billing";

const API_URL = (process.env.AETHERGATE_API_URL ?? "http://127.0.0.1:8080/api/v1").replace(/\/$/, "");

async function read<T>(path: string, token: string): Promise<T[]> {
  const response = await fetch(`${API_URL}/billing/${path}`, {
    cache: "no-store",
    headers: { Authorization: `Bearer ${token}` },
    signal: AbortSignal.timeout(8000),
  });
  if (!response.ok) throw new Error(`billing API answered ${response.status}`);
  return ((await response.json()) as { data: T[] }).data ?? [];
}

/** Read-only. The token stays on the server and money never moves from here. */
export async function loadBilling(): Promise<BillingSnapshot> {
  const token = process.env.AETHERGATE_ADMIN_TOKEN;
  if (!token) return { state: "not_configured" };
  try {
    const [accounts, entries, requests, prices] = await Promise.all([
      read<LedgerAccount>("accounts", token),
      read<LedgerEntry>("entries?limit=50", token),
      read<GatewayRequest>("requests?limit=50", token),
      read<ModelPrice>("prices", token),
    ]);
    return { state: "ready", accounts, entries, requests, prices };
  } catch (error) {
    console.error("billing unavailable", error instanceof Error ? error.message : "unknown");
    return { state: "unavailable" };
  }
}
