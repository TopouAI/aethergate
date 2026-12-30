package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// operation is one row of the list that the API sends. A new row there is a new
// command here, without a new version of the CLI.
type operation struct {
	Name, Summary, Method, Path string
	Fields                      []field
	Approval, Secret            bool
}

type field struct {
	Name, In, Type, Description string
	Required                    bool
}

func (a *app) operation(name string) (operation, error) {
	operations, err := a.operations()
	if err != nil {
		return operation{}, err
	}
	index := slices.IndexFunc(operations, func(o operation) bool { return o.Name == name })
	if index < 0 {
		return operation{}, usageError(fmt.Sprintf("There is no command %q for this login. List them with: aethergate commands", name))
	}
	return operations[index], nil
}

func (a *app) operations() (operations []operation, err error) {
	err = list(a, "agent/operations", &operations)
	return operations, err
}

func (a *app) commands(args []string) error {
	if len(args) > 1 {
		return usageError("commands takes at most one name.")
	}
	if len(args) == 1 {
		found, err := a.operation(args[0])
		if err != nil {
			return err
		}
		a.explain(found)
		return nil
	}
	operations, err := a.operations()
	if err != nil {
		return err
	}
	for _, operation := range operations {
		name := operation.Name
		if operation.Approval {
			name += " *"
		}
		a.printf("%-20s %s\n", name, operation.Summary)
	}
	a.printf("\n* A person has to approve it first. Give the --reason that they should read.\nThe fields of a command: aethergate commands NAME\n")
	return nil
}

func (a *app) explain(o operation) {
	a.printf("%s\n", o.Summary)
	example := "aethergate run " + o.Name
	for index, field := range o.Fields {
		if index == 0 {
			a.printf("\n")
		}
		need := ""
		if field.Required {
			need = "required"
			example += " " + field.Name + "=..."
		}
		kind := field.Type
		if kind == "list" {
			kind = "a,b,c"
		}
		a.printf("  %-28s %-8s %-9s %s\n", field.Name, kind, need, field.Description)
	}
	switch {
	case o.Secret:
		example = "aethergate save-key KEY_ID --to .env"
	case o.Approval:
		example += ` --reason "..."`
	}
	a.printf("\n%s\n", example)
}

// request builds the HTTP request from arguments such as name=Search.
func (o operation) request(arguments []string) (path string, body map[string]any, err error) {
	path, query, given := strings.TrimPrefix(o.Path, "/api/v1/"), url.Values{}, map[string]bool{}
	wrong := func(format string, values ...any) (string, map[string]any, error) {
		return "", nil, usageError(fmt.Sprintf(format, values...) + " See: aethergate commands " + o.Name)
	}
	for _, argument := range arguments {
		name, text, assigned := strings.Cut(argument, "=")
		index := slices.IndexFunc(o.Fields, func(f field) bool { return f.Name == name })
		if !assigned || index < 0 {
			return wrong("%s has no field for %q. Write fields as name=value.", o.Name, argument)
		}
		if given[name] {
			return wrong("%s is given twice.", name)
		}
		given[name] = text != ""
		value, valid := o.Fields[index].parse(text)
		switch in := o.Fields[index].In; {
		case !valid:
			return wrong("%s must be of the type %s.", name, o.Fields[index].Type)
		case in == "path":
			path = strings.Replace(path, "{"+name+"}", url.PathEscape(text), 1)
		case in == "query":
			query.Set(name, text)
		case body == nil:
			body = map[string]any{name: value}
		default:
			body[name] = value
		}
	}
	for _, field := range o.Fields {
		if field.Required && !given[field.Name] {
			return wrong("%s is missing.", field.Name)
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return path, body, nil
}

func (f field) parse(text string) (value any, valid bool) {
	switch f.Type {
	case "integer":
		number, err := strconv.ParseInt(text, 10, 64)
		return number, err == nil
	case "number":
		_, valid := new(big.Rat).SetString(text)
		return json.Number(text), valid && json.Valid([]byte(text))
	case "list":
		items := []string{}
		for item := range strings.SplitSeq(text, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		return items, len(items) > 0
	}
	return text, true
}

func (a *app) run(args []string) error {
	given, rest, err := options(args, "apply=", "reason=")
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageError("Name a command. List them with: aethergate commands")
	}
	operation, err := a.operation(rest[0])
	if err != nil {
		return err
	}
	if operation.Secret {
		return usageError("The secret must not appear here. Write it to a file: aethergate save-key KEY_ID --to .env")
	}
	path, body, err := operation.request(rest[1:])
	if err != nil {
		return err
	}
	var content any // a nil map would be sent as null
	if body != nil {
		content = body
	}
	var answer struct{ Data json.RawMessage }
	switch {
	case operation.Method == http.MethodGet:
	case operation.Approval:
		if strings.TrimSpace(given["reason"]) == "" {
			return usageError("A person has to approve this. Tell them why with --reason \"...\"")
		}
		return a.ask(operation.Method, path, content, given["reason"])
	default:
		var about struct{ Data me }
		if _, err := a.api("GET", "agent", nil, &about, nil); err != nil {
			return err
		}
		change := plan{company: about.Data.OrganizationName}
		change.add("+", strings.TrimSuffix(operation.Summary, "."), nil)
		for _, argument := range rest[1:] {
			name, text, _ := strings.Cut(argument, "=")
			change.add(" ", fmt.Sprintf("%-14s %q", name, text), nil)
		}
		if apply, err := a.confirm(change, given["apply"], "the same command again with"); err != nil || !apply {
			return err
		}
	}
	if _, err := a.api(operation.Method, path, content, &answer, nil); err != nil {
		return err
	}
	return a.printJSON(answer.Data)
}

// ask hands a risky change to a person. It happens when they approve it.
func (a *app) ask(method, path string, body any, reason string) error {
	var answer struct{ Data request }
	if _, err := a.api(method, path, body, &answer, map[string]string{"X-AetherGate-Reason": url.PathEscape(reason)}); err != nil {
		return err
	}
	a.printf("%s: %s\n", answer.Data.ID, answer.Data.Summary)
	return waitingError(fmt.Sprintf("Nothing has changed yet. A person has to approve it: %s\nThen check: aethergate requests %s", a.login.page(), answer.Data.ID))
}

// request is a change that waits for a person, or that a person decided on.
type request struct {
	ID        string     `json:"id"`
	Operation string     `json:"operation"`
	Summary   string     `json:"summary"`
	Reason    string     `json:"reason"`
	Status    string     `json:"status"`
	Result    string     `json:"result,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt time.Time  `json:"expiresAt"`
	DecidedAt *time.Time `json:"decidedAt"`
}

func (a *app) requests(args []string) error {
	if len(args) > 1 {
		return usageError("requests takes at most one ID.")
	}
	var requests []request
	if err := list(a, "agent/requests", &requests); err != nil {
		return err
	}
	if len(args) == 1 {
		requests = slices.DeleteFunc(requests, func(r request) bool { return r.ID != args[0] })
		if len(requests) == 0 {
			return fmt.Errorf("This login has no request %q.", args[0])
		}
	}
	data, err := json.Marshal(requests)
	if err != nil {
		return err
	}
	return a.printJSON(data)
}

// plan is a list of changes that somebody has to see before they happen.
type plan struct {
	company string
	steps   []step
}

type step struct {
	mark string // "+" for a change, "=" for something that exists, "?" for a request
	text string
	do   func() error
}

func (p *plan) add(mark, text string, do func() error) {
	p.steps = append(p.steps, step{mark, text, do})
}

func (p plan) String() string {
	var text strings.Builder
	for _, step := range p.steps {
		fmt.Fprintf(&text, "  %s %s\n", step.mark, step.text)
	}
	return text.String()
}

// id changes with everything that the plan shows, so nobody can apply anything
// else than what was shown.
func (p plan) id(address string) string {
	sum := sha256.Sum256([]byte(address + "\n" + p.company + "\n" + p.String()))
	return hex.EncodeToString(sum[:4])
}

// confirm shows a plan and how to apply it with command. It returns true when
// applied is the ID of this plan.
func (a *app) confirm(p plan, applied, command string) (bool, error) {
	id := p.id(a.login.URL)
	if applied == id {
		return true, nil
	}
	if p.company != "" {
		a.printf("In %q:\n", p.company)
	}
	a.printf("%s\nNothing has changed yet. Show this to the person you work for.\nWhen they agree, run %s --apply %s\n", p, command, id)
	if applied != "" {
		return false, fmt.Errorf("%q is not the ID of this plan. Something is different from what was shown before.", applied)
	}
	return false, nil
}
