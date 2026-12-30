# Edge and ledger

The edge (`apps/edge`) is the only customer-facing entry point for model calls.
The ledger (`internal/ledger`) is the only place where customer money changes.
LiteLLM forwards; it stores no customer, balance or price.

## One call

1. The edge looks up the SHA-256 of the customer's key and checks expiry, the
   organization, and the models the key may use.
2. It accepts only listed OpenAI fields. LiteLLM control fields such as
   `api_base`, `fallbacks` and `mock_response` are refused.
3. In one transaction the ledger checks the key's RPM and TPM, picks the
   customer's contract price or the public price, and holds the highest
   possible cost. If the balance is short the customer gets HTTP 402 and
   nothing reaches a model.
4. `internal/litellm` forwards the call to our own engine or, for models sold
   from there, to [ModelDock](./modeldock.md). Fallbacks are disabled, so a
   self-hosted model never silently becomes an external API.
5. When the call ends, the ledger charges actual usage and frees the hold.

The input part of a hold uses the request size in bytes, which is always at
least the token count. `max_tokens` is added when the customer omits it, so
the output part is a real limit.

## Outcomes

| What happened | Result |
|---|---|
| Finished with usage | `settled`: charged once, however often settlement is retried |
| Failed, or the model reported an error mid-stream | `released`: not charged |
| Customer disconnected | The call may finish for up to 60 seconds and is charged for actual usage |
| Connection to the model cut, or usage missing or inconsistent | `needs_review`: the hold stays until an operator decides |
| Edge crashed | After 12 minutes a sweep moves the request to `needs_review` |
| Ledger unavailable | New calls are refused with 503 |

Charging a disconnected customer for finished output is a commercial choice.
Put it in the contract, or change `DrainTimeout`.

## Known limits

- **Missing usage in streams.** If the inference service omits usage, LiteLLM
  1.108.33 silently substitutes its own estimate. In our test with Chinese text
  it reported 36 output tokens instead of 12. The edge cannot tell the
  difference. Before selling a model, call the service directly and confirm
  that its last stream chunk contains `usage`; for ModelDock models the
  Console's **Test** does this. Daily reconciliation against the inference
  service must also catch this.
- TPM counts finished calls only, so a burst can briefly exceed it.
- Only text chat completions are supported.

## Operating the ledger

Amounts are integers in micros: ¥1 = 1,000,000. Entries and prices cannot be
updated or deleted; corrections are new entries. Finance and platform
administrators may write; customers read only their own figures. Scripts send
`AETHERGATE_ADMIN_TOKEN` as a bearer token and, for writes, `X-AetherGate-Actor`.
See [Accounts and permissions](./access.md).

| Route under `/api/v1/billing` | Purpose |
|---|---|
| `GET accounts`, `entries`, `requests`, `prices` | Read |
| `POST entries` | Top up, refund or adjust. `idempotencyKey` makes retries safe |
| `POST prices` | Add a price version, optionally for one `organizationId` |
| `POST requests/{id}/resolve` | Close a `needs_review` request: `settle` with usage, or `release` with a reason |
