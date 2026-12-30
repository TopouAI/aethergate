# Accounts and permissions

People sign in to the Console with e-mail and password. Every API route checks
the account's role, and a route without a rule is refused.

## Roles

| Role | Belongs to | May do | Second step |
|---|---|---|---|
| Platform administrator | Your company | Everything | Required |
| Finance | Your company | Read organizations and usage; read and write billing; decide what AI tools ask for about money | Required |
| Customer administrator | One customer | Read own usage and billing; manage own projects, keys, colleagues' accounts and AI tools | Required |
| Customer member | One customer | Read own keys and usage | None |

An account has one role and, for customers, one organization. The API takes the
organization from the session and never from the request, so a customer cannot
ask for another customer's data. It refuses a request that names another
organization, and a body that is not exactly one JSON object. Hidden menu items are a convenience; the API
makes the decision. The rules are the `rules` table in
[`access.go`](../../apps/api/internal/httpapi/access.go), and the roles are in
[`roles.go`](../../apps/api/internal/identity/roles.go).

## Signing in

- New accounts and password resets produce a one-time link, valid for 72 hours.
  There is no e-mail sending yet, so whoever creates the account passes the
  link on. The first administrator comes from `create-admin.sh`.
- The second step is a 6-digit code from an authenticator app (TOTP). A code
  works once.
- A session ends after 12 hours, or 2 hours without use. Disabling an account,
  changing its role or resetting it ends its sessions at once.
- Ten wrong passwords or five wrong codes block further tries for 15 minutes.

Passwords are stored as Argon2id hashes, sessions and links only as digests.
Authenticator secrets are encrypted with `AETHERGATE_AUTH_KEY`. Losing that key
means resetting the second step of every account. `auth_events` records
sign-ins and account changes and cannot be edited.

## AI tools

An AI works with its own credential and the
[`aethergate` CLI](../usage/ai-cli.md). It never uses a person's session.

- **Connecting.** `aethergate login` gets a credential that does nothing yet and
  a code. A platform or customer administrator enters the code in the Console and
  chooses the company and an end within 90 days. A code works once, for
  10 minutes. The credential is stored only as a digest.
- **Rights.** An AI acts as an administrator of one company, limited to the
  `operations` table in
  [`operations.go`](../../apps/api/internal/httpapi/operations.go) and to what its
  owner may do now. A route without a row is refused. An AI of a platform
  administrator can start without a company and create exactly one.
- **Approvals.** Changes that move money, set prices or take something away are
  stored as requests. A person with the right for the change itself decides. The
  API writes the summary from the stored request, and exactly that request runs,
  as the person who approved it. Requests expire after 7 days.
- **Secrets.** Keys that an AI creates get their secret only when somebody
  collects it, once. Password links are never given to an AI. An AI that a
  customer connected may collect the secrets of its company, because `save-key`
  writes them to that developer's file; an AI that staff connected may not.
- **Ending.** Disconnecting, a new password, another role or a disabled account
  of the owner end the credential at once and reject what it still waits for.
- **Record.** Every change that an AI makes or asks for, and every decision about
  it, is an audit event with the source `ai`.

## Scripts

`AETHERGATE_ADMIN_TOKEN` is a bearer token that acts as a platform
administrator, for scripts next to the API. Writes must name who acts in
`X-AetherGate-Actor`. The Console removes both headers from requests; of all
bearer tokens it lets only those of AI tools through. Never give this token to an
AI: it is not limited to a company and needs no approvals.

## Known limits

- The attempt limit is per account, so someone who knows an address can keep
  that account blocked. Up to 500 AI logins can wait at the same time, so a flood
  of them blocks new ones. Limit requests per IP address in the reverse proxy.
- No single sign-on, no backup codes and no self-service password reset. An
  administrator resets the password or the second step instead.
- The Console needs HTTPS everywhere except on `localhost`, because the session
  cookie is always `Secure`.
