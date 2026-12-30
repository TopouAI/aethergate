package httpapi

import (
	"net/http"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/internal/ledger"
)

// operation opens a route to AI tools. The CLI downloads this list, so a row
// here is a new command without a new CLI. A route without a row is refused to
// every AI, whoever connected it. A row never gives more than the rule of the
// route gives to the person who connected the AI.
type operation struct {
	Name    string  `json:"name"`
	Summary string  `json:"summary"`
	Fields  []field `json:"fields"`
	// Approval stores the call until a person decides. Every change that takes
	// something away, moves money or gives rights needs it.
	Approval bool `json:"approval"`
	// Secret marks an answer that must not end up in a conversation. The CLI
	// writes it to a file.
	Secret bool `json:"secret"`

	scope scope
	// describe says in one sentence what an approval would do, and refuses what
	// could not work. It reads the stored request, never what the AI claims.
	describe func(h *agentHandler, r *http.Request, agent identity.Agent) (string, error)
}

type scope int

const (
	scopeOrganization scope = iota // inside the organization of the credential
	scopeNew                       // only while the credential has no organization
	scopeAny
)

type field struct {
	Name        string `json:"name"`
	In          string `json:"in"`   // path, query or body
	Type        string `json:"type"` // string, integer, number or list
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

func must(name, kind, description string) field {
	return field{Name: name, In: "body", Type: kind, Required: true, Description: description}
}

func may(name, kind, description string) field {
	return field{Name: name, In: "body", Type: kind, Description: description}
}

func inPath(name, description string) field {
	return field{Name: name, In: "path", Type: "string", Required: true, Description: description}
}

func inQuery(name, kind, description string) field {
	return field{Name: name, In: "query", Type: kind, Description: description}
}

const slugHint = "Short name for URLs, a-z, 0-9 and hyphens. Derived from the name when left out."

var operations = map[string]operation{
	"POST /api/v1/organizations": {Name: "company.create", scope: scopeNew, Summary: "Create the company to import. Works once per login.", Fields: []field{
		must("name", "string", "Company name."), may("slug", "string", slugHint), may("region", "string", "Where its data belongs, for example China East."),
		may("plan", "string", "Evaluation or Enterprise."), may("owner", "string", "E-mail of the contact at the company.")}},
	"GET /api/v1/models": {Name: "models.list", scope: scopeAny, Summary: "List the models that keys can use.", Fields: []field{
		inQuery("q", "string", "Search in ID, name and provider.")}},

	"GET /api/v1/workspaces": {Name: "workspaces.list", Summary: "List workspaces. A workspace groups projects."},
	"POST /api/v1/workspaces": {Name: "workspaces.create", Summary: "Create a workspace.", Fields: []field{
		must("name", "string", "Workspace name."), may("slug", "string", slugHint), may("environment", "string", "production, staging, development or shared.")}},
	"GET /api/v1/projects": {Name: "projects.list", Summary: "List projects.", Fields: []field{inQuery("workspaceId", "string", "Only this workspace.")}},
	"POST /api/v1/projects": {Name: "projects.create", Summary: "Create a project.", Fields: []field{
		must("workspaceId", "string", "From workspaces.list."), must("name", "string", "Project name."), may("slug", "string", slugHint),
		may("owner", "string", "E-mail of the person in charge."), may("budgetUsd", "number", "Planned monthly budget in USD.")}},

	"GET /api/v1/api-keys": {Name: "keys.list", Summary: "List API keys. Secrets are never included.", Fields: []field{
		inQuery("q", "string", "Search in name, prefix, project and models."), inQuery("status", "string", "active, revoked or expired.")}},
	"POST /api/v1/api-keys": {Name: "keys.create", Summary: "Create an API key for a project. Its secret is not returned; a person collects it, or save-key writes it to a file.", Fields: []field{
		must("projectId", "string", "From projects.list."), must("name", "string", "Key name."), must("models", "list", "Model IDs from models.list."),
		may("rpm", "integer", "Requests per minute, 300 by default."), may("tpm", "integer", "Tokens per minute, 2000 times rpm by default."),
		may("expiresAt", "string", "Date such as 2027-06-30. Never by default.")}},
	"POST /api/v1/api-keys/{apiKeyID}/secret": {Name: "keys.collect", Secret: true, Summary: "Get the secret of a key that was created without one. Works once per key.", Fields: []field{
		inPath("apiKeyID", "From keys.list, with secretIssued false.")}},
	"POST /api/v1/api-keys/{apiKeyID}/revoke": {Name: "keys.revoke", Approval: true, describe: describeRevoke, Summary: "Stop an API key for good.", Fields: []field{
		inPath("apiKeyID", "From keys.list.")}},

	"GET /api/v1/users": {Name: "members.list", Summary: "List the people who can sign in to the Console."},
	"POST /api/v1/users": {Name: "members.add", Summary: "Add a person. They can sign in after somebody in the Console sends them a password link.", Fields: []field{
		must("email", "string", "Work e-mail."), must("role", "string", "customer_admin manages the company, customer_member only reads."), may("displayName", "string", "Name.")}},
	"POST /api/v1/users/{userID}/disable": {Name: "members.disable", Approval: true, describe: describeMember("Disable %s. They are signed out at once."), Summary: "Stop a person from signing in.", Fields: []field{
		inPath("userID", "From members.list.")}},
	"POST /api/v1/users/{userID}/enable": {Name: "members.enable", Approval: true, describe: describeMember("Let %s sign in again."), Summary: "Let a disabled person sign in again.", Fields: []field{
		inPath("userID", "From members.list.")}},
	"POST /api/v1/users/{userID}/role": {Name: "members.set-role", Approval: true, describe: describeRole, Summary: "Change what a person may do.", Fields: []field{
		inPath("userID", "From members.list."), must("role", "string", "customer_admin or customer_member.")}},

	"GET /api/v1/billing/accounts": {Name: "billing.balance", Summary: "Show the balance. Amounts are in micros: 1000000 is 1 yuan."},
	"GET /api/v1/billing/entries":  {Name: "billing.entries", Summary: "List top-ups, charges and corrections.", Fields: []field{inQuery("limit", "integer", "1 to 500, 100 by default.")}},
	"GET /api/v1/billing/requests": {Name: "usage.list", Summary: "List model calls with tokens and cost.", Fields: []field{
		inQuery("status", "string", "settled, released, reserved or needs_review."), inQuery("limit", "integer", "1 to 500, 100 by default.")}},
	"GET /api/v1/billing/prices": {Name: "prices.list", scope: scopeAny, Summary: "List model prices in micros per million tokens. Entries without organizationId are the standard price."},
	"POST /api/v1/billing/entries": {Name: "billing.post", Approval: true, describe: describeEntry, Summary: "Top up, refund or correct the balance.", Fields: []field{
		must("kind", "string", ledger.KindTopup+", "+ledger.KindRefund+" or "+ledger.KindAdjustment+"."), must("amountMicros", "integer", "1000000 is 1 yuan. Negative only for an adjustment."),
		must("idempotencyKey", "string", "Your own ID for this payment. The same ID is never booked twice."), may("note", "string", "Contract or payment reference."), may("currency", "string", "CNY by default.")}},
	"POST /api/v1/billing/prices": {Name: "prices.set", Approval: true, describe: describePrice, Summary: "Set the contract price of a model for this company.", Fields: []field{
		must("modelId", "string", "From models.list."), must("inputMicrosPerMillion", "integer", "Per million input tokens. 1000000 is 1 yuan."),
		must("cachedInputMicrosPerMillion", "integer", "Per million cached input tokens."), must("outputMicrosPerMillion", "integer", "Per million output tokens."), may("currency", "string", "CNY by default.")}},
}
