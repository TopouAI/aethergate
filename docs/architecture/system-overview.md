# System Architecture

## Context

```mermaid
flowchart LR
    E["Enterprise administrators"] --> C["AetherGate Console"]
    D["Developers and applications"] --> G["AetherGate Edge"]
    G --> L["LiteLLM Proxy (private)"]
    G --> DB
    C --> A["AetherGate API"]
    A --> L
    L --> SE["Own inference engine"]
    L --> MD["ModelDock"]
    MD --> P["Model providers"]
    L --> EV["Usage events"]
    EV --> W["AetherGate Worker"]
    A --> DB[("PostgreSQL")]
    A --> CA[("Redis")]
    W --> AN[("ClickHouse")]
    A --> AN
```

## Service responsibilities

| Component | Owns | Must not own |
|---|---|---|
| Console | Enterprise management experience, reporting views, Workbench UI | Credentials, authorization truth, direct database access |
| AetherGate Edge | Customer key checks, balance holds, forwarding, settlement. See [Edge and ledger](./edge.md) | Protocol translation, prompts or answers |
| Ledger | Balances, prices, append-only entries | Upstream cost estimates |
| AetherGate API | Enterprise resources, authorization, policies, mappings, audit, reporting APIs | Model request proxying, LiteLLM internal tables |
| AetherGate Worker | Asynchronous ingestion, normalization, exports, notifications | Interactive user requests or primary authorization |
| LiteLLM | Protocol translation, upstream credentials, choosing a node within a model group | Customers, balances, prices, direct customer traffic |
| [ModelDock](./modeldock.md), a separate system | Outside providers, their keys, priorities and failover | AetherGate's customers, balances, prices |
| PostgreSQL | Transactional control-plane configuration | High-volume analytical scans after ClickHouse is introduced |
| PgBouncer | PostgreSQL connection pooling | Schema migrations or ownership of application state |
| Redis | Bounded cache, coordination, rate-related transient state | Durable source of truth |
| ClickHouse | Usage facts and analytical aggregates | Enterprise configuration |

## Database isolation

The initial single-server deployment shares one PostgreSQL instance but isolates applications:

```text
PostgreSQL instance
├── database: litellm
│   └── owner: litellm_user
└── database: aethergate
    └── owner: aethergate_user
```

AetherGate accesses only its own database. Integration with LiteLLM occurs through supported administrative and gateway APIs.

## Connection policy

```text
AetherGate runtime  -> PgBouncer transaction pool -> aethergate database
AetherGate migrate  ------------------------------> aethergate database
LiteLLM startup     ------------------------------> litellm database
```

LiteLLM may use a tested session pool later. Do not route schema migrations through a transaction pool.

## Trust boundaries

- Browser to AetherGate API: authenticated HTTPS; authorization enforced by the API.
- Applications to the edge: customer API keys, stored only as SHA-256 digests.
- Edge to LiteLLM: one key that may only call chat completions. LiteLLM has no public port.
- AetherGate API to LiteLLM Admin API: server-side privileged credential.
- LiteLLM and the API to ModelDock: one key, encrypted in both databases and never shown again.
- Services to databases: private network, distinct least-privilege accounts.
- Usage pipeline: organization and request identifiers with idempotent event processing.

## Evolution

Phase one runs the Edge, API, Console, Worker, LiteLLM, PostgreSQL, PgBouncer, and Redis on a documented single-server foundation. Phase two introduces ClickHouse only after event contracts and retention are stable. OpenMeter is not planned: the ledger already owns balances, and a second metering system would be one more source to reconcile.

