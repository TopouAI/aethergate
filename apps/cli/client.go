package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
)

const maxAnswerBytes = 32 << 20

// client talks to the API through the Console, the only part of AetherGate
// that is reachable from outside.
type client struct {
	address string
	token   string
	http    http.Client
}

func newClient(address, token string) *client {
	return &client{address: address, token: token, http: http.Client{Timeout: time.Minute,
		// A redirect could take the credential to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// consoleAddress accepts any page of the Console. Without HTTPS everybody on
// the way could read the credential, so only this computer may do without.
func consoleAddress(given string) (string, error) {
	address, err := url.Parse(strings.TrimSpace(given))
	if err != nil || address.Host == "" || address.User != nil {
		return "", usageError("Give the full address of the Console, for example --url https://console.example.com")
	}
	host := address.Hostname()
	local := host == "localhost" || net.ParseIP(host).IsLoopback()
	if address.Scheme != "https" && !(address.Scheme == "http" && local) {
		return "", usageError("The address of the Console must start with https://")
	}
	return address.Scheme + "://" + address.Host, nil
}

type apiError struct{ code, message string }

func (e apiError) Error() string { return e.message }

// call sends one request. into, unless it is nil, receives the JSON answer.
func (c *client) call(method, path string, body, into any, headers map[string]string) (status int, err error) {
	var content io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		content = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, c.address+"/api/v1/"+path, content)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "aethergate-cli/"+version+" ("+runtime.GOOS+")")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return 0, fmt.Errorf("The Console does not answer: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
	if err != nil {
		return 0, fmt.Errorf("The answer of the Console broke off: %w", err)
	}
	stranger := fmt.Errorf("%s does not answer like AetherGate (HTTP %d). Check the address.", c.address, response.StatusCode)
	if response.StatusCode >= 300 {
		var failure struct {
			Error struct{ Code, Message string }
		}
		if json.Unmarshal(data, &failure) != nil || failure.Error.Code == "" {
			return response.StatusCode, stranger
		}
		return response.StatusCode, apiError{failure.Error.Code, failure.Error.Message}
	}
	if into != nil && json.Unmarshal(data, into) != nil {
		return response.StatusCode, stranger
	}
	return response.StatusCode, nil
}

// api calls the API with the stored login.
func (a *app) api(method, path string, body, into any, headers map[string]string) (status int, err error) {
	if a.client == nil {
		if a.login, err = loadLogin(); err != nil {
			return 0, err
		}
		a.client = newClient(a.login.URL, a.login.Token)
	}
	status, err = a.client.call(method, path, body, into, headers)
	var failure apiError
	if errors.As(err, &failure) {
		switch failure.code {
		case "approval_pending":
			return status, waitingError("Nobody has approved this login yet.\n" + a.login.instructions())
		case "unauthorized":
			return status, errors.New("This login has ended: it expired, somebody ended it, or nobody approved it in time.\nStart a new one: aethergate login")
		}
	}
	return status, err
}

// list reads a list from the API.
func list[T any](a *app, path string, into *[]T) error {
	var answer struct{ Data []T }
	_, err := a.api("GET", path, nil, &answer, nil)
	*into = answer.Data
	return err
}
