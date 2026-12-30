# ModelDock

AetherGate sells models from two places: our own inference engine, and
ModelDock, a separate system that manages outside providers. ModelDock is the
only outside upstream. Providers, their keys, priorities and failover are
managed there, so AetherGate has no settings for them.

## What ModelDock must offer

The OpenAI interface below one address, with the key as a bearer token:

| Request | Used for |
|---|---|
| `GET /models` | Checking the connection, and choosing models from a list |
| `POST /chat/completions`, plain and streamed | Customers' requests |

Answers must contain `usage`. Streamed ones carry it in the last chunk, because
the edge always sends `stream_options.include_usage`. Customers are billed by
these numbers.

## Selling a model

Platform administrators use the **ModelDock** page in the Console. Scripts can
call the [same routes](../../packages/contracts/openapi/modeldock.yaml).

1. **Connect ModelDock** with its address, which usually ends in `/v1`, and a
   key. Nothing is saved unless ModelDock answers with its models.
2. **Add model**: ModelDock's name for it, the name customers use, the limits
   and the price. Two small real requests then test it. If the result says that
   there are no token counts, have ModelDock fixed before selling the model:
   LiteLLM would silently bill its own estimate.
3. Create a key that may use the model on the **API keys** page.

## What happens to a request

The edge treats it like any other request: key, limits, price, hold and
settlement. See [Edge and ledger](./edge.md). Only the last step differs, where
LiteLLM sends it to ModelDock instead of our engine.

- A model runs on our engine or on ModelDock, never on both, and there is no
  fallback in either direction. Moving a model from our engine to ModelDock
  needs an explicit confirmation, because its requests then leave our servers.
- Everything the customer sends arrives unchanged, except for the model's name.
- One customer request is at most one ModelDock request. Retrying and switching
  between providers is ModelDock's job. Failed requests are not charged.
- While ModelDock is turned off, its models are hidden from `/v1/models` and
  answer 503 before any money is held. Requests already running finish.

## The key

- The API encrypts it with `AETHERGATE_VAULT_KEK` and binds it to the address.
  If somebody changes the address in the database, the key becomes unreadable
  instead of being sent there.
- LiteLLM keeps its own copy, encrypted with `LITELLM_SALT_KEY`.
- No page, route or log shows it. Every change of the address or the key needs
  the key again.

## When something is wrong

| Situation | What to do |
|---|---|
| ModelDock's key was replaced | **Change address or key**. The next request uses the new one; with several LiteLLM workers it takes up to 30 seconds |
| LiteLLM's database was reset or restored | **Test connection**, which also gives LiteLLM the settings again |
| `AETHERGATE_VAULT_KEK` was changed or lost | **Change address or key** |
| ModelDock misbehaves | **Turn off**. This needs neither ModelDock nor LiteLLM |

The settings are the entry `modeldock` in LiteLLM. Do not edit it in LiteLLM's
own UI: the Console would not know, and overwrites it later.
