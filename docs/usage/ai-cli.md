# Let an AI operate AetherGate

AI tools such as Claude Code operate AetherGate with one command line program,
`aethergate`. You say what you want, and developers only put an address and a
key into their program. The [Chinese version](./ai-cli.zh-CN.md) has the same
content.

## Get the program

`npm run local` builds it into `tmp/local`. Otherwise, from the repository root:

```bash
go build -o aethergate ./apps/cli/cmd/aethergate                                    # this computer
GOOS=windows GOARCH=amd64 go build -o aethergate.exe ./apps/cli/cmd/aethergate      # Windows, from another system
```

It is a single file without dependencies. Put it where the AI can run it.

## Import a company

1. Tell the AI, for example: "Use `aethergate` to import Example Tech with three
   projects and one key for each. Read `aethergate help` first. The Console is
   https://console.example.com."
2. The AI shows a code. Sign in to the Console, open **AI access**, enter the
   code, and choose **A new company that the AI creates** and how long the login
   may last.
3. The AI shows its plan. Nothing changes until you agree.
4. Finish on the **AI access** page: approve the top-up, get the keys for the
   developers, and create password links for the people of the company.
5. The developers set the base URL and the key in their program. Model calls use
   the normal HTTPS interface, which works like the OpenAI API.

A customer administrator can connect an AI in the same way. It then belongs to
that company, and it can also write a new key straight into a file such as
`.env`, without showing it.

## What an AI may do

| By itself, after you agree in the conversation | Only after a person approves it in the Console | Never |
|---|---|---|
| Read the company's projects, keys, people, usage, prices and balance | Top up, refund or correct the balance | See another company |
| Create the one company to import | Set prices | See passwords and password links |
| Create workspaces, projects and keys | Revoke a key | Approve its own requests or connect another AI |
| Add people | Disable or enable a person, change a role | Change routing, providers, the vault and other platform settings |

Only an AI that staff connected can ask for changes to money, and only staff
approve them. Keys and people are approved by staff or by the company's own
administrator.

## How it stays safe

- **No passwords.** The AI gets its own credential when a person enters its
  code. It ends after 1 to 90 days, when you disconnect it, and together with the
  account of the person who connected it.
- **One company.** The API takes the company from the credential, never from the
  request, and checks every call.
- **Plan first.** Every change needs the ID of the plan that was shown. When
  anything is different meanwhile, the ID no longer fits and nothing happens.
- **No secrets in conversations.** A key that an AI creates has no usable secret
  until a person gets it in the Console or `save-key` writes it to a file.
  `save-key` refuses files that Git would commit.
- **Everything is recorded** in the audit log, with the AI and its person.

Enter a code only when you started the login yourself. Whoever sends you a code
wants access to your company.

## Known limits

- The plan comes from the CLI. An AI that calls the API without the CLI could
  skip it. The limit to one company, the approvals and the record come from the
  API, so it cannot get around those.
- An AI that may read files can open the file that `save-key` wrote. Use it only
  with your own AI and your own key.
- Staff can sign in from every network that reaches the Console. Limiting them to
  the internal network or a VPN is not built yet.
- There are no finished downloads yet, and no update check.
