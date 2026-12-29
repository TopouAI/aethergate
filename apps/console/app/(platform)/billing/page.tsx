import { BillingPage } from "@/components/billing/billing-page";
import { loadBilling } from "@/lib/billing-server";

export const dynamic = "force-dynamic";

export default async function Page() {
  return <BillingPage snapshot={await loadBilling()} />;
}
