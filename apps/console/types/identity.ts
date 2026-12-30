export type Role = "platform_admin" | "finance" | "customer_admin" | "customer_member";

export type Permission = "platform.manage" | "organizations.read" | "keys.read" | "keys.manage" | "projects.manage" | "usage.read" | "billing.read" | "billing.write" | "users.manage"
  | "agents.manage" | "agents.approve";

export type SessionUser = {
  id: string;
  email: string;
  displayName: string;
  role: Role;
  organizationId?: string;
  organizationName?: string;
};

export type Session = {
  user: SessionUser;
  stage: "enroll_mfa" | "verify_mfa" | "full";
  permissions: Permission[];
};

export type UserAccount = {
  id: string;
  email: string;
  displayName: string;
  role: Role;
  organizationId: string;
  organizationName: string;
  status: "invited" | "active" | "disabled";
  /** No password yet and no link that still works. */
  needsLink: boolean;
  mfa: boolean;
  lastLoginAt: string | null;
  createdAt: string;
};

export const roleNames: Record<Role, string> = {
  platform_admin: "Platform administrator",
  finance: "Finance",
  customer_admin: "Customer administrator",
  customer_member: "Customer member",
};
