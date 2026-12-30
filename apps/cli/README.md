# AetherGate CLI

`aethergate` lets AI tools operate AetherGate for a person. How to use it is in
[Let an AI operate AetherGate](../../docs/usage/ai-cli.md), and the rules behind
it are in [Accounts and permissions](../../docs/architecture/access.md#ai-tools).

- `cli.go` has the help text, the options and the exit codes.
- `client.go` and `login.go` talk to the Console and keep the credential in the
  user's configuration folder, readable only by that user.
- `run.go` reaches every operation that the API offers. The list comes from
  [`operations.go`](../api/internal/httpapi/operations.go), so a new row there is
  a new command here without a new version of the CLI.
- `import.go` compares a file with what exists and adds what is missing.
- `savekey.go` writes the secret of a key to a file.

It uses only the Go standard library and never connects to the database.

```bash
go test ./apps/cli/                                    # without a server
go test -run CLI ./apps/api/internal/httpapi/          # against the real API, needs AETHERGATE_TEST_DATABASE_URL
```
