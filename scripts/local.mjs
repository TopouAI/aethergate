// Runs the whole console on this computer, without Docker:
//
//   npm run local                 database, API, edge, console and two sample customers
//   npm run local -- --db-only    only an empty database for the Go tests, apart from the one above
//
// Everything lives in tmp/local, which Git ignores. Delete that folder to start
// again from nothing. Use it for test data only. tools/mockllm stands in for
// LiteLLM and also pretends to be ModelDock.
import { spawn, spawnSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const home = path.join(root, "tmp", "local");
const windows = process.platform === "win32";
const testDatabase = process.argv.includes("--db-only");
const ports = { database: testDatabase ? 55434 : 55433, api: 8080, edge: 8090, console: 3000, mock: 18000 };
const postgresVersion = "17.12.0-beta.19";

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { stdio: "inherit", cwd: root, ...options });
  if (result.status !== 0) throw new Error(`${path.basename(command)} ${args[0]} failed`);
}

function findGo() {
  for (const candidate of ["go", "C:\\Go\\bin\\go.exe", "C:\\Program Files\\Go\\bin\\go.exe", "/usr/local/go/bin/go"]) {
    if (spawnSync(candidate, ["version"]).status === 0) return candidate;
  }
  throw new Error("Go was not found. Install Go 1.26 or newer.");
}

function installPostgres() {
  const platform = `${windows ? "windows" : process.platform}-${process.arch}`;
  const bin = path.join(home, "postgres", "node_modules", "@embedded-postgres", platform, "native", "bin");
  if (!existsSync(bin)) {
    console.log("Downloading PostgreSQL 17 (first run only)...");
    mkdirSync(path.join(home, "postgres"), { recursive: true });
    writeFileSync(path.join(home, "postgres", "package.json"), '{"private":true}\n');
    run("npm", ["install", "--no-audit", "--no-fund", `@embedded-postgres/${platform}@${postgresVersion}`], { cwd: path.join(home, "postgres"), shell: windows });
  }
  return (name) => path.join(bin, windows ? `${name}.exe` : name);
}

function loadSecrets() {
  const file = path.join(home, "secrets.json");
  const secret = () => randomBytes(32).toString("hex");
  const saved = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {};
  const secrets = { database: secret(), serviceToken: secret(), authKey: secret(), vaultKey: randomBytes(32).toString("base64"), ...saved };
  writeFileSync(file, JSON.stringify(secrets, null, 2), { mode: 0o600 });
  return secrets;
}

const children = [];
function start(name, command, args, options) {
  const child = spawn(command, args, { cwd: root, stdio: ["ignore", "inherit", "inherit"], ...options });
  child.on("exit", (code) => { if (!stopping) { console.error(`${name} stopped (${code}).`); stop(1); } });
  children.push(child);
}

let stopping = false;
let stopDatabase = () => {};
function stop(code = 0) {
  if (stopping) return;
  stopping = true;
  for (const child of children) child.kill();
  stopDatabase();
  process.exit(code);
}
process.on("SIGINT", () => stop());
process.on("SIGTERM", () => stop());

async function waitFor(url) {
  for (let attempt = 0; attempt < 120; attempt++) {
    if (await fetch(url).then((response) => response.ok, () => false)) return;
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
  throw new Error(`${url} did not start`);
}

function connectAPI(token) {
  return async (method, route, body) => {
    const response = await fetch(`http://127.0.0.1:${ports.api}/api/v1/${route}`, { method, body: body && JSON.stringify(body), headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", "X-AetherGate-Actor": "local-setup" } });
    const payload = await response.json();
    if (!response.ok) throw new Error(`${route}: ${payload.error?.message}`);
    return payload;
  };
}

async function createSampleAccounts(call) {
  if ((await call("GET", "users")).data.length > 0) return;
  const links = [];
  const account = async (label, input) => {
    const { passwordToken } = await call("POST", "users", input);
    links.push([label, input.email, `http://localhost:${ports.console}/set-password#${passwordToken}`]);
  };
  await account("Platform administrator", { email: "admin@example.test", displayName: "Admin", role: "platform_admin" });
  await account("Finance", { email: "finance@example.test", displayName: "Finance", role: "finance" });
  for (const [letter, amount] of [["a", 100_000_000], ["b", 250_000_000]]) {
    const { data } = await call("POST", "organizations", { name: `Sample customer ${letter.toUpperCase()}`, slug: `sample-${letter}`, plan: "Evaluation", region: "cn-east", owner: `admin@customer-${letter}.test` });
    await call("POST", "billing/entries", { organizationId: data.id, kind: "topup", amountMicros: amount, idempotencyKey: "sample-topup" });
    await account(`Customer ${letter.toUpperCase()} administrator`, { email: `admin@customer-${letter}.test`, displayName: `Admin ${letter.toUpperCase()}`, role: "customer_admin", organizationId: data.id });
    await account(`Customer ${letter.toUpperCase()} member`, { email: `member@customer-${letter}.test`, displayName: `Member ${letter.toUpperCase()}`, role: "customer_member", organizationId: data.id });
  }
  const file = path.join(home, "password-links.txt");
  writeFileSync(file, links.map((link) => link.join("\n  ")).join("\n\n") + "\n", { mode: 0o600 });
  console.log(`\nSample accounts are ready. Each link sets a password, works once and expires in 72 hours:\n`);
  console.log(readFileSync(file, "utf8"));
}

try {
  mkdirSync(home, { recursive: true });
  const secrets = loadSecrets();
  const postgres = installPostgres();
  const data = path.join(home, testDatabase ? "test-data" : "data");
  if (!existsSync(path.join(data, "PG_VERSION"))) {
    const passwordFile = path.join(home, "initdb-password");
    writeFileSync(passwordFile, secrets.database, { mode: 0o600 });
    run(postgres("initdb"), ["-D", data, "-U", "postgres", "-E", "UTF8", "--locale=C", "--auth=scram-sha-256", `--pwfile=${passwordFile}`], { stdio: ["ignore", "ignore", "inherit"] });
  }
  if (spawnSync(postgres("pg_ctl"), ["-D", data, "status"]).status !== 0) {
    run(postgres("pg_ctl"), ["-D", data, "-w", "-l", `${data}.log`, "-o", `-p ${ports.database} -h 127.0.0.1`, "start"], { stdio: "ignore" });
  }
  stopDatabase = () => spawnSync(postgres("pg_ctl"), ["-D", data, "-m", "fast", "stop"]);
  const databaseURL = `postgres://postgres:${secrets.database}@127.0.0.1:${ports.database}/postgres?sslmode=disable`;
  const env = { ...process.env, AETHERGATE_DATABASE_URL: databaseURL, AETHERGATE_ADMIN_TOKEN: secrets.serviceToken, AETHERGATE_AUTH_KEY: secrets.authKey, AETHERGATE_API_ADDR: `127.0.0.1:${ports.api}`,
    AETHERGATE_VAULT_KEK: secrets.vaultKey, AETHERGATE_EDGE_ADDR: `127.0.0.1:${ports.edge}`, LITELLM_BASE_URL: `http://127.0.0.1:${ports.mock}`, LITELLM_MASTER_KEY: "local", LITELLM_EDGE_KEY: "local" };
  const go = findGo();
  run(go, ["run", "./apps/api/cmd/migrate"], { env });
  if (testDatabase) {
    console.log(`\nBefore go test, set AETHERGATE_TEST_DATABASE_URL to:\n${databaseURL}\n\nPress Ctrl+C to stop.`);
    setInterval(() => {}, 1 << 30);
  } else {
    const startGo = (name, source, args = []) => {
      const program = path.join(home, windows ? `${name}.exe` : name);
      run(go, ["build", "-o", program, source]);
      start(name, program, args, { env });
    };
    startGo("mockllm", "./tools/mockllm", ["-addr", `127.0.0.1:${ports.mock}`]);
    startGo("api", "./apps/api/cmd/server");
    startGo("edge", "./apps/edge/cmd/edge");
    await waitFor(`http://127.0.0.1:${ports.api}/readyz`);
    await waitFor(`http://127.0.0.1:${ports.edge}/readyz`);
    const call = connectAPI(secrets.serviceToken);
    await createSampleAccounts(call);
    // The stand-in for LiteLLM forgets the ModelDock settings when it stops.
    if ((await call("GET", "modeldock")).data.connection) await call("POST", "modeldock/test");
    start("Console", process.execPath, [path.join(root, "node_modules", "next", "dist", "bin", "next"), "dev", "-H", "127.0.0.1", "-p", String(ports.console)],
      { cwd: path.join(root, "apps", "console"), env: { ...process.env, AETHERGATE_API_URL: `http://127.0.0.1:${ports.api}/api/v1` } });
    await waitFor(`http://127.0.0.1:${ports.console}/api/health`);
    console.log(`\nConsole: http://localhost:${ports.console}   Press Ctrl+C to stop.`);
    console.log(`Customers' entry point: http://127.0.0.1:${ports.edge}/v1`);
    console.log(`Pretend ModelDock: address http://127.0.0.1:${ports.mock}/modeldock/v1, key mock-modeldock-key`);
  }
} catch (error) {
  console.error(error instanceof Error ? error.message : error);
  stop(1);
}
