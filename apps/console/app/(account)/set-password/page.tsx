import type { Metadata } from "next";

import { SetPasswordForm } from "@/components/account/set-password-form";

export const metadata: Metadata = { title: "Set password" };

export default function Page() {
  return <SetPasswordForm />;
}
