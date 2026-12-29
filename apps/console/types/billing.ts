/** Money is in micros: 1 currency unit = 1,000,000 micros. */
export type LedgerAccount = {
  organizationId: string;
  organizationName: string;
  currency: string;
  balanceMicros: number;
  heldMicros: number;
  availableMicros: number;
};

export type LedgerEntry = {
  id: string;
  organizationId: string;
  kind: "topup" | "charge" | "refund" | "adjustment";
  amountMicros: number;
  balanceAfterMicros: number;
  requestId: string | null;
  note: string;
  createdBy: string;
  createdAt: string;
};

export type GatewayRequest = {
  id: string;
  organizationId: string;
  modelId: string;
  status: "reserved" | "settled" | "released" | "needs_review";
  holdMicros: number;
  chargeMicros: number;
  inputTokens: number;
  cachedInputTokens: number;
  outputTokens: number;
  reason: string;
  latencyMs: number;
  firstTokenMs: number;
  createdAt: string;
};

export type ModelPrice = {
  id: string;
  modelId: string;
  organizationId: string | null;
  currency: string;
  inputMicrosPerMillion: number;
  cachedInputMicrosPerMillion: number;
  outputMicrosPerMillion: number;
  effectiveFrom: string;
};

/** Null: this role may not see balances. */
export type BillingSnapshot =
  | { state: "unavailable" }
  | { state: "ready"; accounts: LedgerAccount[] | null; entries: LedgerEntry[] | null; requests: GatewayRequest[]; prices: ModelPrice[] };
