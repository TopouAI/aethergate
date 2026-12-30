# AetherGate LiteLLM Stack

This stack prepares the initial infrastructure for AetherGate:

- PostgreSQL 17
- PgBouncer 1.25
- Valkey 8 (Redis protocol)
- LiteLLM 1.108.33, private, pinned by digest
- AetherGate Edge (customer entry point), API and database migration
- Separate `litellm` and `aethergate` databases
- Secure random credential generation
- Database backup and verification scripts

## Architecture

```text
Public Internet
      |
      | HTTPS (your reverse proxy)
      v
AetherGate Edge :8090 ---> PgBouncer ---> PostgreSQL (ledger)
      |
      v
LiteLLM (private) ---> your inference engine, ModelDock
  |                  |
  | direct DB        | Redis
  v                  v
PostgreSQL         Valkey

AetherGate API :8080 (local only)
  |
  | runtime queries
  v
PgBouncer
  |
  v
PostgreSQL
```

LiteLLM initially connects directly to PostgreSQL because its Prisma schema
initialization and upgrade process is more reliable without transaction
pooling. PgBouncer is already configured for:

- `litellm`: session pooling, optional after validation
- `aethergate`: transaction pooling for normal application traffic

AetherGate migrations should use the direct PostgreSQL URL.

## 1. Upload the stack

```bash
sudo mkdir -p /opt/aethergate-litellm-stack
sudo chown -R "$USER":"$USER" /opt/aethergate-litellm-stack
cd /opt/aethergate-litellm-stack
```

Copy all files from this package into that directory.

## 2. Generate credentials

```bash
chmod +x *.sh
./init-env.sh
```

This creates:

```text
.env
aethergate-backend.env
secrets/pgbouncer_users.txt
```

All three files contain secrets and must never be committed to Git.

Then edit `SELF_HOSTED_MODEL` and `SELF_HOSTED_API_BASE` in `.env` to point at
your vLLM or SGLang service. ModelDock is connected later in the Console, not
here.

Keep a copy of `AETHERGATE_AUTH_KEY`, `AETHERGATE_VAULT_KEK` and
`LITELLM_SALT_KEY` outside this server. The database backups cannot be fully
used without them.

## 3. Validate and start

```bash
docker compose config --quiet
docker compose up -d --build
./provision-edge-key.sh
```

Check startup:

```bash
docker compose ps
docker compose logs -f litellm
```

The first LiteLLM startup may take longer while database tables are created.

## 4. Entry points

| Service | Default address | Who may use it |
|---|---|---|
| Edge | `127.0.0.1:8090` | Customers, through an HTTPS reverse proxy |
| API | `127.0.0.1:8080` | The Console and scripts on this server |
| LiteLLM UI | `127.0.0.1:4000/ui` | Operators, through an SSH tunnel |

People sign in through the Console, which is not part of this stack yet: run
`npm ci`, `npm run build` and then, in `apps/console`,
`npm run start -- -H 127.0.0.1` on the same server, and put HTTPS in front of
port 3000. Set `AETHERGATE_API_URL` if the API is not on `127.0.0.1:8080`. Create the first
administrator with:

```bash
./create-admin.sh name@company.com https://console.example.com
```

See [Accounts and permissions](../../../docs/architecture/access.md).

Never publish LiteLLM. Calls that skip the edge are not checked or charged.
See [Edge and ledger](../../../docs/architecture/edge.md) for pricing and top-ups,
[ModelDock](../../../docs/architecture/modeldock.md) for selling its models, and
[Upgrading LiteLLM](../../../docs/deployment/litellm-upgrade.md) when moving an
existing server.

## 5. Database access for local AetherGate development

PostgreSQL and PgBouncer are deliberately not exposed publicly.

Create an SSH tunnel from Windows PowerShell:

```powershell
ssh -L 6432:127.0.0.1:6432 -L 5433:127.0.0.1:5433 root@YOUR_SERVER_IP
```

Keep the terminal open.

Pooled AetherGate runtime connection:

```text
postgresql://aethergate_user:<AETHERGATE_DB_PASSWORD>@127.0.0.1:6432/aethergate
```

Direct AetherGate migration connection:

```text
postgresql://aethergate_user:<AETHERGATE_DB_PASSWORD>@127.0.0.1:5433/aethergate
```

Read the password:

```bash
grep '^AETHERGATE_DB_PASSWORD=' .env
```

Never expose PostgreSQL 5433 or PgBouncer 6432 to the whole Internet. If you
temporarily change `PGBOUNCER_BIND_IP=0.0.0.0`, restrict the cloud security
group to your own public IP and understand that the connection is not using
TLS.

## 7. Verify the installation

```bash
./verify.sh
```

Manual health check:

```bash
curl http://127.0.0.1:4000/health/liveliness
```

## 8. Inspect PgBouncer

```bash
source .env

docker exec \
  -e PGPASSWORD="$PGBOUNCER_ADMIN_PASSWORD" \
  -it aethergate-pgbouncer \
  psql -h 127.0.0.1 -p 5432 \
  -U pgbouncer_admin -d pgbouncer \
  -c "SHOW POOLS;"
```

## 9. Optional: route LiteLLM through PgBouncer

The safe default is:

```text
LITELLM_DB_HOST=postgres
```

After LiteLLM has initialized successfully and you have tested backups, you
may try:

```bash
sed -i 's/^LITELLM_DB_HOST=postgres$/LITELLM_DB_HOST=pgbouncer/' .env
docker compose up -d --force-recreate litellm
docker compose logs -f litellm
```

The `litellm` pool uses session mode for better Prisma compatibility. Before
every LiteLLM upgrade, make a backup and consider switching the host back to
`postgres` while schema changes are applied.

## 10. Back up both databases

```bash
./backup.sh
```

Backups are written to:

```text
backups/
```

Copy them to another server or object storage. A backup stored only on the
same server is not sufficient disaster recovery.

## 11. Useful commands

```bash
docker compose ps
docker compose logs -f
docker compose restart litellm
docker compose down
docker compose pull
docker compose up -d
```

Do not run this unless you intentionally want to delete all database and Redis
data:

```bash
docker compose down -v
```

## Existing New API stack

This stack uses unique container, network and volume names. Host ports are
configurable:

- Edge: `8090`, local only
- API: `8080`, local only
- LiteLLM: `4000`, local only
- Direct PostgreSQL: `5433`, local only
- PgBouncer: `6432`, local only

Change the values in `.env` if any host port is already occupied.
