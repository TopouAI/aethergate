package cli

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const exampleFile = `{
  "company": {"name": "Example Tech", "slug": "example-tech", "region": "China East", "plan": "Enterprise"},
  "models": ["model-id-from-models.list"],
  "projects": [
    {"name": "Support bot"},
    {"name": "Document search", "models": ["another-model-id"], "rpm": 600}
  ],
  "members": [
    {"email": "li@example.com", "name": "Li Ming", "role": "admin"},
    {"email": "wang@example.com", "name": "Wang Fang", "role": "member"}
  ],
  "topUp": {"amount": "10000.00", "note": "Contract 2026-031"}
}
`

const importHelp = `Write: aethergate import company.json
The file, see: aethergate import --example
  company   Leave it out when this login already belongs to a company. slug, region and plan are optional.
  models    What the keys may use. A project can have its own list. IDs: aethergate run models.list
  projects  Each gets one API key. rpm is the limit of requests per minute, 300 by default.
  members   People who may sign in to the Console. An admin manages the company, a member only reads.
  topUp     The first payment in yuan. A person has to approve it.
Every part except projects is optional. What exists already stays as it is.`

// topUpKey makes sure that the first payment is booked once per company, also
// when the import runs again.
const topUpKey = "import-topup"

type importFile struct {
	Company struct {
		Name   string `json:"name"`
		Slug   string `json:"slug"`
		Region string `json:"region"`
		Plan   string `json:"plan"`
	} `json:"company"`
	Models   []string `json:"models"`
	Projects []struct {
		Name   string   `json:"name"`
		Slug   string   `json:"slug"`
		Models []string `json:"models"`
		RPM    int      `json:"rpm"`
	} `json:"projects"`
	Members []struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Role  string `json:"role"`
	} `json:"members"`
	TopUp *struct {
		Amount json.Number `json:"amount"`
		Note   string      `json:"note"`
	} `json:"topUp"`

	topUpMicros int64
}

var memberRoles = map[string]string{"admin": "customer_admin", "member": "customer_member"}

// readImportFile reads and checks everything that needs no server.
func readImportFile(name string) (importFile, error) {
	var file importFile
	data, err := os.ReadFile(name)
	if err != nil {
		return file, err
	}
	if data, err = plainText(data); err != nil {
		return file, fmt.Errorf("%s: %w", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return file, fmt.Errorf("%s: %w", name, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return file, fmt.Errorf("%s: only one JSON object may be in the file", name)
	}
	var problems []string
	problem := func(format string, values ...any) { problems = append(problems, fmt.Sprintf("  "+format, values...)) }
	if len(file.Projects) == 0 {
		problem("projects: name at least one")
	}
	seen := map[string]bool{}
	for index := range file.Projects {
		project := &file.Projects[index]
		if project.Name = strings.TrimSpace(project.Name); project.Name == "" || seen[strings.ToLower(project.Name)] {
			problem("projects[%d]: needs a name of its own", index)
		}
		seen[strings.ToLower(project.Name)] = true
		if len(project.Models) == 0 {
			project.Models = file.Models
		}
		if len(project.Models) == 0 {
			problem("projects[%d]: name its models, or models for the whole company", index)
		}
		if project.RPM < 0 {
			problem("projects[%d]: rpm cannot be negative", index)
		}
		project.RPM = cmp.Or(project.RPM, 300)
	}
	clear(seen)
	for index := range file.Members {
		member := &file.Members[index]
		if member.Email = strings.ToLower(strings.TrimSpace(member.Email)); !strings.Contains(member.Email, "@") || seen[member.Email] {
			problem("members[%d]: needs an e-mail of its own", index)
		}
		seen[member.Email] = true
		if memberRoles[member.Role] == "" {
			problem(`members[%d]: role must be "admin" or "member"`, index)
		}
	}
	if file.TopUp != nil {
		if file.topUpMicros, err = micros(file.TopUp.Amount.String()); err != nil {
			problem("topUp: %v", err)
		}
		if utf8.RuneCountInString(file.TopUp.Note) > 200 {
			problem("topUp: keep the note under 200 characters")
		}
	}
	if len(problems) > 0 {
		return file, fmt.Errorf("%s needs changes:\n%s", name, strings.Join(problems, "\n"))
	}
	return file, nil
}

// plainText accepts what Windows tools write: a byte order mark, or UTF-16 as
// PowerShell does when it redirects output to a file.
func plainText(data []byte) ([]byte, error) {
	if rest, found := bytes.CutPrefix(data, []byte{0xEF, 0xBB, 0xBF}); found {
		data = rest
	} else if rest, found := bytes.CutPrefix(data, []byte{0xFF, 0xFE}); found {
		units := make([]uint16, len(rest)/2)
		for index := range units {
			units[index] = binary.LittleEndian.Uint16(rest[2*index:])
		}
		data = []byte(string(utf16.Decode(units)))
	}
	if !utf8.Valid(data) {
		return nil, errors.New("save the file as UTF-8")
	}
	return data, nil
}

// micros converts an amount in yuan exactly. 1 yuan is 1,000,000 micros.
func micros(amount string) (int64, error) {
	whole, fraction, _ := strings.Cut(amount, ".")
	value, err := strconv.ParseUint(whole+fraction+strings.Repeat("0", max(0, 6-len(fraction))), 10, 63)
	if err != nil || len(fraction) > 6 || value == 0 {
		return 0, errors.New(`amount must be a positive number of yuan, for example "10000.00"`)
	}
	return int64(value), nil
}

type (
	project struct{ ID, Name string }
	apiKey  struct {
		ID, Name, Status string
		ProjectID        *string
		Models           []string
		SecretIssued     bool
	}
	member struct {
		Email, Role string
		NeedsLink   bool
	}
)

// state is what AetherGate has already.
type state struct {
	me         me
	models     []struct{ ID string }
	prices     []struct{ ModelID string }
	workspaces []struct{ ID, Name string }
	projects   []project
	keys       []apiKey
	members    []member
	accounts   []struct{ AvailableMicros int64 }
	entries    []struct{ IdempotencyKey string }
	requests   []request
}

func (a *app) loadState() (state, error) {
	var now state
	var about struct{ Data me }
	if _, err := a.api("GET", "agent", nil, &about, nil); err != nil {
		return now, err
	}
	now.me = about.Data
	err := errors.Join(list(a, "models", &now.models), list(a, "billing/prices", &now.prices))
	if now.me.OrganizationID != "" {
		err = errors.Join(err, list(a, "workspaces", &now.workspaces), list(a, "projects", &now.projects), list(a, "api-keys?status=active", &now.keys),
			list(a, "users", &now.members), list(a, "billing/accounts", &now.accounts), list(a, "billing/entries?limit=500", &now.entries), list(a, "agent/requests", &now.requests))
	}
	return now, err
}

// key returns the active key of a project.
func (s state) key(projectID string) (apiKey, bool) {
	index := slices.IndexFunc(s.keys, func(key apiKey) bool { return key.ProjectID != nil && *key.ProjectID == projectID })
	if index < 0 {
		return apiKey{}, false
	}
	return s.keys[index], true
}

func (s state) waitingTopUp() (request, bool) {
	index := slices.IndexFunc(s.requests, func(r request) bool { return r.Operation == "billing.post" && r.Status == "pending" })
	if index < 0 {
		return request{}, false
	}
	return s.requests[index], true
}

func (a *app) importCompany(args []string) error {
	given, rest, err := options(args, "apply=", "example")
	if err != nil {
		return err
	}
	if given["example"] != "" {
		a.printf("%s", exampleFile)
		return nil
	}
	if len(rest) != 1 {
		return usageError(importHelp)
	}
	file, err := readImportFile(rest[0])
	if err != nil {
		return err
	}
	now, err := a.loadState()
	if err != nil {
		return err
	}
	changes, warnings, err := a.planImport(file, now)
	if err != nil {
		return err
	}
	for _, warning := range warnings {
		a.printf("Note: %s\n", warning)
	}
	apply, err := a.confirm(changes, given["apply"], `aethergate import "`+rest[0]+`"`)
	if err != nil || !apply {
		return err
	}
	for _, step := range changes.steps {
		if step.do == nil {
			continue
		}
		if err := step.do(); err != nil {
			return fmt.Errorf("Stopped at: %s\n%w\nThe steps before it are done. Run the import again to continue with the rest.", step.text, err)
		}
		if step.mark == "?" {
			a.printf("Asked for: %s\n", step.text)
		} else {
			a.printf("Done: %s\n", step.text)
		}
	}
	return a.reportImport()
}

// planImport compares the file with what exists.
func (a *app) planImport(file importFile, now state) (changes plan, warnings []string, err error) {
	changes.company = now.me.OrganizationName
	name := strings.TrimSpace(file.Company.Name)
	create := func(path string, body map[string]any, id *string) func() error {
		return func() error {
			for field, value := range body { // leave the defaults to the server
				if value == "" {
					delete(body, field)
				}
			}
			var answer struct{ Data struct{ ID string } }
			_, err := a.api("POST", path, body, &answer, nil)
			if id != nil {
				*id = answer.Data.ID
			}
			return err
		}
	}

	switch {
	case now.me.OrganizationID == "" && name == "":
		return changes, nil, errors.New("company: give its name, because this login has no company yet")
	case now.me.OrganizationID == "":
		text := fmt.Sprintf("company    %q", name)
		for _, detail := range [][2]string{{"slug", file.Company.Slug}, {"region", file.Company.Region}, {"plan", file.Company.Plan}} {
			if detail[1] != "" {
				text += fmt.Sprintf(", %s %q", detail[0], detail[1])
			}
		}
		body := map[string]any{"name": name, "slug": file.Company.Slug, "region": file.Company.Region, "plan": file.Company.Plan}
		for _, person := range file.Members {
			if person.Role == "admin" {
				body["owner"] = person.Email
				text += ", contact " + person.Email
				break
			}
		}
		changes.add("+", text, create("organizations", body, nil))
	case name != "" && !strings.EqualFold(name, now.me.OrganizationName):
		return changes, nil, fmt.Errorf("This login belongs to %q, but the file is about %q.\nTo import another company, log in again: aethergate login", now.me.OrganizationName, name)
	default:
		changes.add("=", fmt.Sprintf("company    %q exists", now.me.OrganizationName), nil)
	}

	// Customers think in projects. The workspace that the API needs is one that
	// exists, or a single one for everything.
	var workspaceID string
	if len(now.workspaces) > 0 {
		workspace := now.workspaces[len(now.workspaces)-1] // the oldest
		workspaceID = workspace.ID
		changes.add("=", fmt.Sprintf("workspace  %q exists", workspace.Name), nil)
	} else {
		changes.add("+", `workspace  "Default"`, create("workspaces", map[string]any{"name": "Default"}, &workspaceID))
	}

	priced := func(model string) bool {
		return slices.ContainsFunc(now.prices, func(price struct{ ModelID string }) bool { return price.ModelID == model })
	}
	checked := map[string]bool{}
	for _, wanted := range file.Projects {
		for _, model := range wanted.Models {
			if checked[model] {
				continue
			}
			checked[model] = true
			if !slices.ContainsFunc(now.models, func(offered struct{ ID string }) bool { return offered.ID == model }) {
				return changes, nil, fmt.Errorf("There is no model %q. List them with: aethergate run models.list", model)
			}
			if !priced(model) {
				warnings = append(warnings, fmt.Sprintf("%q has no price yet, so calls to it fail. An administrator or finance has to set one.", model))
			}
		}
		projectID := new(string)
		if index := slices.IndexFunc(now.projects, func(p project) bool { return strings.EqualFold(p.Name, wanted.Name) }); index >= 0 {
			*projectID = now.projects[index].ID
			changes.add("=", fmt.Sprintf("project    %q exists", wanted.Name), nil)
		} else {
			changes.add("+", fmt.Sprintf("project    %q", wanted.Name), func() error {
				return create("projects", map[string]any{"workspaceId": workspaceID, "name": wanted.Name, "slug": wanted.Slug}, projectID)()
			})
		}
		if key, found := now.key(*projectID); found {
			changes.add("=", fmt.Sprintf("key        %s for %q exists: %s", key.ID, wanted.Name, strings.Join(key.Models, ", ")), nil)
			continue
		}
		changes.add("+", fmt.Sprintf("key        for %q: %s, %d requests per minute", wanted.Name, strings.Join(wanted.Models, ", "), wanted.RPM), func() error {
			return create("api-keys", map[string]any{"projectId": *projectID, "name": wanted.Name, "models": wanted.Models, "rpm": wanted.RPM}, nil)()
		})
	}

	admins := 0
	for _, person := range now.members {
		if person.Role == memberRoles["admin"] {
			admins++
		}
	}
	for _, wanted := range file.Members {
		role := memberRoles[wanted.Role]
		if index := slices.IndexFunc(now.members, func(m member) bool { return strings.EqualFold(m.Email, wanted.Email) }); index >= 0 {
			text := fmt.Sprintf("member     %s exists", wanted.Email)
			if now.members[index].Role != role {
				text += " with another role. Change it with: aethergate run members.set-role"
			}
			changes.add("=", text, nil)
			continue
		}
		if wanted.Role == "admin" {
			admins++
		}
		changes.add("+", fmt.Sprintf("member     %s as %s", wanted.Email, wanted.Role), create("users", map[string]any{"email": wanted.Email, "displayName": wanted.Name, "role": role}, nil))
	}
	if admins == 0 {
		warnings = append(warnings, "the company has no administrator yet, so nobody there can manage it.")
	}

	booked := slices.ContainsFunc(now.entries, func(entry struct{ IdempotencyKey string }) bool { return entry.IdempotencyKey == topUpKey })
	waiting, isWaiting := now.waitingTopUp()
	switch {
	case file.TopUp == nil:
		if !slices.ContainsFunc(now.accounts, func(account struct{ AvailableMicros int64 }) bool { return account.AvailableMicros > 0 }) && !isWaiting {
			warnings = append(warnings, "the balance is zero, so calls fail until somebody tops it up.")
		}
	case booked:
		changes.add("=", "top-up     is booked already", nil)
	case isWaiting:
		changes.add("=", "top-up     waits for an approval: "+waiting.Summary, nil)
	default:
		reason := "First payment, part of the import of this company."
		body := map[string]any{"kind": "topup", "amountMicros": file.topUpMicros, "idempotencyKey": topUpKey, "note": strings.TrimSpace(file.TopUp.Note)}
		changes.add("?", fmt.Sprintf("top-up     %s yuan, note %q. A person has to approve it", file.TopUp.Amount, file.TopUp.Note), func() error {
			_, err := a.api("POST", "billing/entries", body, nil, map[string]string{"X-AetherGate-Reason": url.PathEscape(reason)})
			return err
		})
	}
	return changes, warnings, nil
}

// reportImport says what developers need and what is left for people.
func (a *app) reportImport() error {
	now, err := a.loadState()
	if err != nil {
		return err
	}
	a.printf("\n%q is ready.\n", now.me.OrganizationName)
	if now.me.EdgeURL != "" {
		a.printf("Developers call %s/v1 with the key of their project. It works like the OpenAI API.\n", now.me.EdgeURL)
	}
	var uncollected, invited []string
	for _, key := range slices.Backward(now.keys) { // the oldest first, as in the file
		if !key.SecretIssued {
			uncollected = append(uncollected, fmt.Sprintf("%s (%s)", key.ID, key.Name))
		}
	}
	for _, person := range slices.Backward(now.members) {
		if person.NeedsLink {
			invited = append(invited, person.Email)
		}
	}
	_, topUp := now.waitingTopUp()
	if len(uncollected)+len(invited) == 0 && !topUp {
		return nil
	}
	a.printf("\nLeft for a person, at %s\n", a.login.page())
	if topUp {
		a.printf("  - approve the top-up\n")
	}
	if len(uncollected) > 0 {
		a.printf("  - get the new keys and give them to the developers. A key works only after that:\n    %s\n", strings.Join(uncollected, "\n    "))
	}
	if len(invited) > 0 {
		a.printf("  - send password links to %s\n", strings.Join(invited, ", "))
	}
	if now.me.MayCollectKeys && len(uncollected) > 0 {
		a.printf("\nIf the developer uses this computer, you can write a key to a file instead: aethergate save-key KEY_ID --to .env\n")
	}
	return nil
}
