/** Never contains the key, only when it was saved. */
export type ModelDockConnection = {
  baseUrl: string;
  enabled: boolean;
  keySavedAt: string;
  updatedBy: string;
  updatedAt: string;
  lastCheck: { ok: boolean; problem: string; message: string; latencyMs: number; modelCount: number; checkedAt: string };
};

export type ModelDockModel = {
  /** The name customers use. */
  id: string;
  /** ModelDock's own name. */
  name: string;
  provider: string;
  contextWindow: number;
  maxOutputTokens: number;
};

export type ModelDockOffer = { name: string; provider: string };

export type ModelDockModelTest = { ok: boolean; message: string; latencyMs: number; reportsUsage: boolean };
