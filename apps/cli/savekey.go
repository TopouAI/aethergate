package cli

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
)

var variablePrefix = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// saveKey is the only way to get the secret of a key through the CLI. It goes
// straight to a file, so it never becomes part of a conversation with an AI.
func (a *app) saveKey(args []string) error {
	given, rest, err := options(args, "to=", "prefix=")
	if err != nil {
		return err
	}
	file, prefix := given["to"], cmp.Or(given["prefix"], "AETHERGATE")
	if len(rest) != 1 || file == "" || !variablePrefix.MatchString(prefix) {
		return usageError("Write: aethergate save-key KEY_ID --to .env\nWith --prefix OPENAI the names are OPENAI_API_KEY and OPENAI_BASE_URL, which OpenAI libraries read by themselves.")
	}
	if err := refuseCommitted(file); err != nil {
		return err
	}
	names := []string{prefix + "_API_KEY", prefix + "_BASE_URL"}
	content, err := os.ReadFile(file)
	created := errors.Is(err, fs.ErrNotExist)
	if err != nil && !created {
		return err
	}
	for _, name := range names {
		if regexp.MustCompile(`(?m)^\s*(export\s+)?` + name + `\s*=`).Match(content) {
			return fmt.Errorf("%s already sets %s. Remove that line, or choose other names with --prefix.", file, name)
		}
	}
	// Open the file first: the API gives the secret only once.
	output, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var answer struct {
		Secret string
		Meta   struct{ EdgeURL string }
	}
	if _, err := a.api("POST", "api-keys/"+url.PathEscape(rest[0])+"/secret", nil, &answer, nil); err != nil {
		output.Close()
		if created {
			os.Remove(file)
		}
		return err
	}
	lines := names[0] + "=" + answer.Secret + "\n"
	if answer.Meta.EdgeURL != "" {
		lines += names[1] + "=" + answer.Meta.EdgeURL + "/v1\n"
	}
	if len(content) > 0 && !bytes.HasSuffix(content, []byte("\n")) {
		lines = "\n" + lines
	}
	_, err = output.WriteString(lines)
	if err := errors.Join(err, output.Close()); err != nil {
		return fmt.Errorf("The secret could not be written to %s: %w\nIt is lost, because it is given out only once. Revoke this key and create a new one.", file, err)
	}
	a.printf("Wrote %s to %s. Do not open or print that file.\n", names[0], file)
	if answer.Meta.EdgeURL == "" {
		a.notef("The address for model calls is not configured in AetherGate. Ask your provider for it and add %s.", names[1])
	}
	return nil
}

// refuseCommitted keeps secrets out of Git. A tracked file counts as not
// ignored, whatever .gitignore says.
func refuseCommitted(file string) error {
	full, err := realPath(file)
	if err != nil {
		return err
	}
	for folder := filepath.Dir(full); ; folder = filepath.Dir(folder) {
		if _, err := os.Stat(filepath.Join(folder, ".git")); err == nil {
			break
		}
		if folder == filepath.Dir(folder) {
			return nil // not in a repository
		}
	}
	err = exec.Command("git", "-C", filepath.Dir(full), "check-ignore", "--quiet", "--", full).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return fmt.Errorf("%s could end up in Git. Add it to .gitignore first, or choose another file.", file)
	}
	if err != nil {
		return fmt.Errorf("Git cannot tell whether %s is ignored: %w", file, err)
	}
	return nil
}

// realPath follows links, because Git has to be asked about the file that is
// really written.
func realPath(file string) (string, error) {
	full, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	if target, err := filepath.EvalSymlinks(full); err == nil {
		return target, nil
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(full)) // the file is new
	return filepath.Join(folder, filepath.Base(full)), err
}
