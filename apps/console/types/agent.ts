import type { Role } from "@/types/identity";

/** An AI tool that somebody connected. */
export type AgentTool = {
  id: string;
  name: string;
  /** Empty until the AI has created its company. */
  organizationId: string;
  organizationName: string;
  /** Empty when a customer looks at a tool that staff connected. */
  ownerEmail: string;
  ownerRole: Role;
  status: "active" | "expired" | "revoked";
  approvedAt: string;
  expiresAt: string;
  lastUsedAt: string | null;
};

/** An AI tool that waits for somebody to enter its code. */
export type AgentLogin = {
  name: string;
  requestedFrom: string;
  createdAt: string;
  expiresAt: string;
};

/** A risky change that an AI asked for. */
export type AgentRequest = {
  id: string;
  agentName: string;
  organizationName: string;
  operation: string;
  method: string;
  path: string;
  body: string;
  /** What it does, written by the API. */
  summary: string;
  /** Why, written by the AI. */
  reason: string;
  status: "pending" | "running" | "done" | "failed" | "rejected" | "expired";
  result: string;
  createdAt: string;
  expiresAt: string;
  decidedAt: string | null;
  decidedBy: string;
};

export type AgentActivity = {
  id: string;
  createdAt: string;
  organizationId: string;
  actor: string;
  ai: string;
  operation: string;
  summary: string;
  outcome: "success" | "failure" | "denied";
  decision: "" | "waiting" | "approved" | "rejected";
  error: string;
};
