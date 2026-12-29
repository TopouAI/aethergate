# Accounts and permissions

People sign in to the Console with e-mail and password. Every API route checks
the account's role, and a route without a rule is refused.

## Roles

| Role | Belongs to | May do | Second step |
|---|---|---|---|
| Platform administrator | Your company | Everything | Required |
| Finance | Your company | Read organizations and usage; read and write billing | Required |
| Customer administrator | One customer | Read own keys, usage and billing; manage colleagues' accounts | Required |
| Customer member | One customer | Read own keys and usage | None |

An account has one role and, for customers, one organization. The API takes the
organization from the session and never from the request, so a customer cannot
ask for another customer's data. Hidden menu items are a convenience; the API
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

## Scripts

`AETHERGATE_ADMIN_TOKEN` is a bearer token that acts as a platform
administrator, for scripts next to the API. Writes must name who acts in
`X-AetherGate-Actor`. The Console removes both headers from browser requests.

## Known limits

- The attempt limit is per account, so someone who knows an address can keep
  that account blocked. Limit requests per IP address in the reverse proxy.
- No single sign-on, no backup codes and no self-service password reset. An
  administrator resets the password or the second step instead.
- The Console needs HTTPS everywhere except on `localhost`, because the session
  cookie is always `Secure`.
