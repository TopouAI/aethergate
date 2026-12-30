# Upgrading LiteLLM

We run the official image, unmodified and pinned by digest, on the long-term
support line. The current pin is **1.108.33**, published 2026-12-18.

Never use `latest`, `lts` or `main-stable`. On 2026-10-21 version 1.107.0 and
several moving tags [contained credential-stealing malware](https://docs.litellm.ai/blog/security-incident-oct-21-2026).

## Every upgrade

1. Pick a release that has been public for at least 7 days. A security fix may
   go sooner with a named approver.
2. Read its release notes and the LiteLLM security advisories.
3. Put the new tag **and digest** in `.env.example`, `init-env.sh` and
   `compose.yaml`, and open a pull request. The `stack` CI job runs the real
   image against the contract and smoke tests. A failure blocks the upgrade.
4. On the server run `./backup.sh`, change `LITELLM_IMAGE` in `.env`, then
   `docker compose pull litellm && docker compose up -d litellm`.
5. Run `./verify.sh` and watch the Billing page for `Needs review`.

To go back, restore the previous `LITELLM_IMAGE`. If the old version does not
start because the database schema moved on, restore the `litellm` backup too.
Customer balances are in the separate `aethergate` database and are not touched.

## From 1.92.0 to this version

This release also changes the stack around LiteLLM. An existing `.env` keeps
its old values until you edit it.

1. Run `./backup.sh`.
2. Copy the new variables from `.env.example`: `LITELLM_IMAGE`, `REDIS_IMAGE`,
   `LITELLM_EDGE_KEY`, `AETHERGATE_ADMIN_TOKEN`, `AETHERGATE_AUTH_KEY`,
   `AETHERGATE_VAULT_KEK` and `SELF_HOSTED_*`. Generate `AETHERGATE_VAULT_KEK`
   with `openssl rand -base64 32` and the other three secrets with
   `openssl rand -hex 32`; the edge key must start with `sk-`.
3. Set `LITELLM_BIND_IP=127.0.0.1`. **Anyone calling port 4000 directly loses
   access**, so move them to the edge first.
4. LiteLLM no longer receives the whole `.env`. If models added in its UI refer
   to provider keys there, move those keys to `litellm.env`.
5. `docker compose up -d --build`, then `./provision-edge-key.sh` and `./verify.sh`.

Redis is replaced by Valkey on a new volume. The old `aethergate_redis_data`
volume is left in place for rollback.

## Adding ModelDock to a server that already has the edge

The API now needs `AETHERGATE_VAULT_KEK` in `.env`; without it Compose refuses
to start. Skip the first command if the line is already there.

```bash
echo "AETHERGATE_VAULT_KEK=$(openssl rand -base64 32)" >> .env
./backup.sh
docker compose up -d --build
```

Keep a copy of the value outside the server, next to `AETHERGATE_AUTH_KEY`.
Then connect [ModelDock](../architecture/modeldock.md) in the Console.
