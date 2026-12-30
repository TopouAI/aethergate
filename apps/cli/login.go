package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// login is what the credentials file holds.
type login struct {
	URL       string    `json:"url"`
	Token     string    `json:"token"`
	Code      string    `json:"code"` // for the person who approves it
	ExpiresAt time.Time `json:"expiresAt"`
}

func (l login) page() string { return l.URL + "/ai-access" }

func (l login) instructions() string {
	return fmt.Sprintf(`Ask the person you work for to do this before %s:
  1. Open %s and sign in.
  2. Enter the code %s and choose the company.
Then run: aethergate whoami --wait`, l.ExpiresAt.Local().Format("15:04"), l.page(), l.Code)
}

func credentialsFile() (string, error) {
	if file := os.Getenv("AETHERGATE_CREDENTIALS_FILE"); file != "" {
		return file, nil
	}
	folder, err := os.UserConfigDir()
	return filepath.Join(folder, "aethergate", "credentials.json"), err
}

func loadLogin() (login, error) {
	file, err := credentialsFile()
	if err != nil {
		return login{}, err
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return login{}, errors.New("Not logged in. Run: aethergate login --url https://the-address-of-the-console")
	}
	if err != nil {
		return login{}, err
	}
	var stored login
	if err := json.Unmarshal(data, &stored); err != nil {
		return login{}, fmt.Errorf("%s is damaged. Delete it and log in again.", file)
	}
	return stored, nil
}

// save replaces the credentials file in one step. Only its owner may read it.
func (l login) save() error {
	file, err := credentialsFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(file), ".credentials-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(data)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), file)
}

func (a *app) startLogin(args []string) error {
	given, rest, err := options(args, "url=", "name=")
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageError("login takes only --url and --name.")
	}
	previous, previousErr := loadLogin()
	address, err := consoleAddress(cmp.Or(given["url"], previous.URL))
	if err != nil {
		return err
	}
	var answer struct {
		Data struct {
			Token, UserCode string
			ExpiresAt       time.Time
		}
	}
	name := map[string]string{"name": cmp.Or(given["name"], "AI tool")}
	if _, err := newClient(address, "").call("POST", "agent/logins", name, &answer, nil); err != nil {
		return err
	}
	started := login{URL: address, Token: answer.Data.Token, Code: answer.Data.UserCode, ExpiresAt: answer.Data.ExpiresAt}
	if err := started.save(); err != nil {
		return fmt.Errorf("The login could not be stored: %w", err)
	}
	a.printf("%s\n", started.instructions())
	if previousErr == nil {
		var old struct{ Data me }
		if _, err := newClient(previous.URL, previous.Token).call("GET", "agent", nil, &old, nil); err == nil {
			a.notef("\nThe earlier login for %q is no longer used here, but it works until %s. A person can end it on the same page.",
				cmp.Or(old.Data.OrganizationName, "a new company"), old.Data.ExpiresAt.Local().Format(time.DateOnly))
		}
	}
	return nil
}

// me is what the API says about this login.
type me struct {
	Name             string
	OrganizationID   string
	OrganizationName string
	MayCollectKeys   bool
	ExpiresAt        time.Time
	EdgeURL          string
}

// Shorter than the two minutes after which many AI tools stop a command.
var approvalWait, approvalPoll = 100 * time.Second, 2 * time.Second

func (a *app) whoami(args []string) error {
	given, rest, err := options(args, "wait")
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageError("whoami takes only --wait.")
	}
	var answer struct{ Data json.RawMessage }
	var waiting waitingError
	for end := time.Now().Add(approvalWait); ; time.Sleep(approvalPoll) {
		_, err = a.api("GET", "agent", nil, &answer, nil)
		if given["wait"] == "" || !errors.As(err, &waiting) || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		return err
	}
	var about me
	if err := json.Unmarshal(answer.Data, &about); err != nil {
		return err
	}
	if err := a.printJSON(answer.Data); err != nil {
		return err
	}
	if about.OrganizationID == "" {
		a.notef("This login may create one new company. See: aethergate import --example")
	}
	return nil
}

func (a *app) logout([]string) error {
	// 401: the login has ended already, or nobody ever approved it.
	if status, err := a.api("POST", "agent/logout", nil, nil, nil); err != nil && status != http.StatusUnauthorized {
		return err
	}
	file, err := credentialsFile()
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	a.printf("Logged out. Requests that wait for an approval stay open.\n")
	return nil
}
