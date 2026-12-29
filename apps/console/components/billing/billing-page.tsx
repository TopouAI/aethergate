import { AlertTriangle, CircleDollarSign, Hourglass, ReceiptText, Wallet } from "lucide-react";
import type { ReactNode } from "react";

import type { BillingSnapshot, GatewayRequest, LedgerEntry } from "@/types/billing";

function money(micros: number, currency: string, digits = 2) {
  return new Intl.NumberFormat("zh-CN", { style: "currency", currency, minimumFractionDigits: digits, maximumFractionDigits: digits }).format(micros / 1_000_000);
}

/** Totals never add different currencies together. */
function totals(items: Array<{ currency: string; micros: number }>) {
  const sums = new Map<string, number>();
  for (const item of items) sums.set(item.currency, (sums.get(item.currency) ?? 0) + item.micros);
  return sums.size === 0 ? "—" : Array.from(sums, ([currency, micros]) => money(micros, currency)).join(" + ");
}

const time = new Intl.DateTimeFormat("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false, timeZone: "Asia/Shanghai" });

const requestStatus: Record<GatewayRequest["status"], { label: string; style: string }> = {
  settled: { label: "Settled", style: "bg-emerald-400/10 text-emerald-300 ring-emerald-400/20" },
  released: { label: "Not charged", style: "bg-slate-400/10 text-slate-400 ring-slate-400/20" },
  needs_review: { label: "Needs review", style: "bg-amber-400/10 text-amber-300 ring-amber-400/20" },
  reserved: { label: "Running", style: "bg-brand-400/10 text-brand-300 ring-brand-400/20" },
};

const entryKind: Record<LedgerEntry["kind"], string> = { topup: "Top-up", charge: "Usage", refund: "Refund", adjustment: "Adjustment" };

function Panel({ title, hint, children }: { title: string; hint: string; children: ReactNode }) {
  return (
    <section className="glass-panel min-w-0 overflow-hidden rounded-2xl">
      <div className="border-b border-veil/8 px-4 py-3">
        <h2 className="text-sm font-medium text-slate-100">{title}</h2>
        <p className="mt-0.5 text-xs text-slate-500">{hint}</p>
      </div>
      <div className="overflow-x-auto">{children}</div>
    </section>
  );
}

function DataTable({ label, head, empty, children }: { label: string; head: Array<[string, "left" | "right"]>; empty: boolean; children: ReactNode }) {
  if (empty) return <p className="p-8 text-center text-xs text-slate-500">Nothing here yet.</p>;
  return (
    <table aria-label={label} className="w-full text-xs whitespace-nowrap text-slate-300 tabular-nums">
      <thead>
        <tr className="text-[11px] text-slate-500">
          {head.map(([name, align]) => <th key={name} scope="col" className={`px-4 py-2.5 font-medium ${align === "right" ? "text-right" : "text-left"}`}>{name}</th>)}
        </tr>
      </thead>
      <tbody className="[&_td]:px-4 [&_td]:py-2.5 [&_tr]:border-t [&_tr]:border-veil/6">{children}</tbody>
    </table>
  );
}

export function BillingPage({ snapshot }: { snapshot: BillingSnapshot }) {
  const header = (
    <section>
      <div className="mb-2 flex items-center gap-2 text-[11px] font-medium text-brand-300"><CircleDollarSign size={13} /> Ledger</div>
      <h1 className="text-2xl font-semibold tracking-[-0.035em] text-heading sm:text-3xl">Billing</h1>
      <p className="mt-2 max-w-2xl text-sm leading-6 text-slate-400">Customer balances, held amounts and per-request charges. Every figure comes from the ledger; there is no sample data on this page.</p>
    </section>
  );
  if (snapshot.state !== "ready") {
    return (
      <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
        {header}
        <div className="glass-panel rounded-2xl p-6 text-sm text-slate-300">
          {snapshot.state === "not_configured"
            ? "Billing is off. Start the API with PostgreSQL, then set the same AETHERGATE_ADMIN_TOKEN for the API and the Console server."
            : "The ledger cannot be read right now. Check that the API is running and that both sides use the same AETHERGATE_ADMIN_TOKEN."}
        </div>
      </div>
    );
  }

  const { accounts, entries, requests, prices } = snapshot;
  const currencyOf = new Map(accounts.map((account) => [account.organizationId, account.currency]));
  const nameOf = new Map(accounts.map((account) => [account.organizationId, account.organizationName]));
  const review = requests.filter((request) => request.status === "needs_review").length;
  const metrics = [
    { label: "Customer balance", value: totals(accounts.map((a) => ({ currency: a.currency, micros: a.balanceMicros }))), hint: `${accounts.length} accounts`, icon: Wallet },
    { label: "Held by running calls", value: totals(accounts.map((a) => ({ currency: a.currency, micros: a.heldMicros }))), hint: "Returned or charged when calls end", icon: Hourglass },
    { label: "Charged", value: totals(requests.map((r) => ({ currency: currencyOf.get(r.organizationId) ?? "CNY", micros: r.chargeMicros }))), hint: `Latest ${requests.length} requests`, icon: ReceiptText },
    { label: "Needs review", value: String(review), hint: "Usage could not be confirmed", icon: AlertTriangle },
  ];

  return (
    <div className="mx-auto flex w-full max-w-[1760px] flex-col gap-5">
      {header}
      <section className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {metrics.map((metric) => (
          <div key={metric.label} className="glass-panel flex items-start justify-between rounded-2xl p-4">
            <div>
              <p className="text-xs text-slate-400">{metric.label}</p>
              <p className="mt-2 text-xl font-semibold text-heading tabular-nums">{metric.value}</p>
              <p className="mt-1 text-[11px] text-slate-500">{metric.hint}</p>
            </div>
            <span className="rounded-lg bg-brand-400/10 p-2 text-brand-300"><metric.icon size={15} /></span>
          </div>
        ))}
      </section>

      <Panel title="Accounts" hint="Available = balance − held. New calls are refused when it runs out.">
        <DataTable label="Accounts" empty={accounts.length === 0} head={[["Customer", "left"], ["Balance", "right"], ["Held", "right"], ["Available", "right"]]}>
          {accounts.map((a) => (
            <tr key={a.organizationId}>
              <td className="text-slate-100">{a.organizationName}</td>
              <td className="text-right">{money(a.balanceMicros, a.currency)}</td>
              <td className="text-right">{money(a.heldMicros, a.currency)}</td>
              <td className={`text-right font-medium ${a.availableMicros > 0 ? "text-slate-100" : "text-rose-300"}`}>{money(a.availableMicros, a.currency)}</td>
            </tr>
          ))}
        </DataTable>
      </Panel>

      <Panel title="Requests" hint="Latest 50 calls through the edge. Times are in Beijing time.">
        <DataTable label="Requests" empty={requests.length === 0} head={[["Time", "left"], ["Customer", "left"], ["Model", "left"], ["Status", "left"], ["Input", "right"], ["Cached", "right"], ["Output", "right"], ["First token", "right"], ["Charge", "right"]]}>
          {requests.map((r) => (
            <tr key={r.id} title={r.reason ? `${r.id} · ${r.reason}` : r.id}>
              <td>{time.format(new Date(r.createdAt))}</td>
              <td>{nameOf.get(r.organizationId) ?? r.organizationId}</td>
              <td className="font-mono text-[11px]">{r.modelId}</td>
              <td><span className={`rounded-full px-2 py-0.5 text-[11px] ring-1 ring-inset ${requestStatus[r.status].style}`}>{requestStatus[r.status].label}</span></td>
              <td className="text-right">{r.inputTokens.toLocaleString()}</td>
              <td className="text-right">{r.cachedInputTokens.toLocaleString()}</td>
              <td className="text-right">{r.outputTokens.toLocaleString()}</td>
              <td className="text-right">{r.firstTokenMs ? `${r.firstTokenMs.toLocaleString()} ms` : "—"}</td>
              <td className="text-right text-slate-100">{money(r.chargeMicros, currencyOf.get(r.organizationId) ?? "CNY", 6)}</td>
            </tr>
          ))}
        </DataTable>
      </Panel>

      <div className="grid gap-5 2xl:grid-cols-2">
        <Panel title="Ledger entries" hint="Append-only. Mistakes are corrected with a new entry.">
          <DataTable label="Ledger entries" empty={entries.length === 0} head={[["Time", "left"], ["Customer", "left"], ["Type", "left"], ["By", "left"], ["Amount", "right"], ["Balance after", "right"]]}>
            {entries.map((e) => {
              const currency = currencyOf.get(e.organizationId) ?? "CNY";
              return (
                <tr key={e.id} title={e.note || e.requestId || e.id}>
                  <td>{time.format(new Date(e.createdAt))}</td>
                  <td>{nameOf.get(e.organizationId) ?? e.organizationId}</td>
                  <td>{entryKind[e.kind]}</td>
                  <td>{e.createdBy}</td>
                  <td className="text-right text-slate-100">{e.amountMicros > 0 ? "+" : ""}{money(e.amountMicros, currency, 6)}</td>
                  <td className="text-right">{money(e.balanceAfterMicros, currency, 6)}</td>
                </tr>
              );
            })}
          </DataTable>
        </Panel>
        <Panel title="Prices per million tokens" hint="Prices are versioned. A change never affects past charges.">
          <DataTable label="Prices" empty={prices.length === 0} head={[["Model", "left"], ["Applies to", "left"], ["Input", "right"], ["Cached", "right"], ["Output", "right"], ["From", "right"]]}>
            {prices.map((p) => (
              <tr key={p.id}>
                <td className="font-mono text-[11px] text-slate-100">{p.modelId}</td>
                <td>{p.organizationId ? nameOf.get(p.organizationId) ?? p.organizationId : "All customers"}</td>
                <td className="text-right">{money(p.inputMicrosPerMillion, p.currency)}</td>
                <td className="text-right">{money(p.cachedInputMicrosPerMillion, p.currency)}</td>
                <td className="text-right">{money(p.outputMicrosPerMillion, p.currency)}</td>
                <td className="text-right">{time.format(new Date(p.effectiveFrom))}</td>
              </tr>
            ))}
          </DataTable>
        </Panel>
      </div>
    </div>
  );
}
