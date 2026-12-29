package httpapi

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
)

// world is one real database with two customers, reached only over HTTP.
type world struct {
	t       *testing.T
	handler http.Handler
	pool    *pgxpool.Pool
	id      string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	url := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("AETHERGATE_TEST_DATABASE_URL is not set")
	}
	service, err := identity.Open(t.Context(), url, make([]byte, 32), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w := &world{t: t, pool: pool, id: strings.ToLower(ledger.NewID(""))}
	w.handler = NewHandlerWithOptions(discardLogger(), Options{Repository: platform.NewMemoryRepository(), Source: "test", Identity: service, ServiceToken: testAdminToken})
	for _, letter := range []string{"a", "b"} {
		w.exec(`INSERT INTO organizations (id, name, slug, status, region, owner_email) VALUES ($1, $1, $1, 'active', 'cn', 'o@example.test')`, w.org(letter))
	}
	return w
}

func (w *world) org(letter string) string { return letter + "-" + w.id }
func (w *world) mail(name string) string  { return name + "-" + w.id + "@example.test" }
func (w *world) password(n string) string { return "a long password " + n }
func (w *world) exec(sql string, a ...any) {
	w.t.Helper()
	w.must(w.pool.Exec(w.t.Context(), sql, a...))
}
func (w *world) must(_ any, err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

type reply struct {
	status int
	cookie string
	body   string
	Data   struct {
		ID     string
		Secret string
		Stage  string
		Status string
		User   identity.Principal
	}
	PasswordToken string
}

func (w *world) call(cookie, method, path, body string, headers ...string) reply {
	w.t.Helper()
	response := call(w.handler, cookie, method, "/api/v1/"+path, body, headers...)
	result := reply{status: response.Code, body: response.Body.String()}
	_ = json.Unmarshal([]byte(result.body), &result)
	for _, item := range response.Result().Cookies() {
		if !item.Secure || !item.HttpOnly || item.SameSite != http.SameSiteLaxMode || item.Path != "/" || item.Domain != "" {
			w.t.Errorf("weak cookie %v", item)
		}
		result.cookie = item.Value
	}
	return result
}

func (w *world) want(status int, r reply) reply {
	w.t.Helper()
	if r.status != status {
		w.t.Fatalf("got %d %s, want %d", r.status, r.body, status)
	}
	return r
}

func (w *world) create(name string, role identity.Role, organization string) reply {
	w.t.Helper()
	body := fmt.Sprintf(`{"email":%q,"role":%q,"organizationId":%q}`, w.mail(name), role, organization)
	return w.want(201, w.call("", "POST", "users", body, "Authorization", "Bearer "+testAdminToken, actorHeader, "setup"))
}

func (w *world) setPassword(token, password string) reply {
	return w.call("", "POST", "auth/set-password", fmt.Sprintf(`{"token":%q,"password":%q}`, token, password))
}

func (w *world) login(name, password string) reply {
	return w.call("", "POST", "auth/login", fmt.Sprintf(`{"email":%q,"password":%q}`, strings.ToUpper(w.mail(name)), password))
}

// code is an independent authenticator app.
func code(secret string, offset int64) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, time.Now().Unix()/30+offset)
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff)%1000000)
}

func (w *world) verify(cookie, code string) reply {
	return w.call(cookie, "POST", "auth/mfa", fmt.Sprintf(`{"code":%q}`, code))
}

// signIn creates an account and takes it through the real first sign-in.
func (w *world) signIn(name string, role identity.Role, organization string) (id, cookie, secret string) {
	w.t.Helper()
	created := w.create(name, role, organization)
	w.want(204, w.setPassword(created.PasswordToken, w.password(name)))
	session := w.want(200, w.login(name, w.password(name)))
	if session.Data.Stage == "enroll_mfa" {
		secret = w.want(200, w.call(session.cookie, "GET", "auth/mfa", "")).Data.Secret
		session = w.want(200, w.verify(session.cookie, code(secret, -1)))
	}
	if session.Data.Stage != "full" {
		w.t.Fatalf("not signed in: %s", session.body)
	}
	return created.Data.ID, session.cookie, secret
}

func TestFirstSignIn(t *testing.T) {
	w := newWorld(t)
	created := w.create("boss", identity.PlatformAdmin, "")
	if created.Data.Status != "invited" {
		t.Errorf("status %s", created.Data.Status)
	}
	w.want(401, w.login("boss", ""))
	w.want(422, w.setPassword(created.PasswordToken, "short"))
	w.want(422, w.setPassword(created.PasswordToken, "aaaaaaaaaaaaaaaa"))
	w.want(204, w.setPassword(created.PasswordToken, w.password("1")))
	w.want(410, w.setPassword(created.PasswordToken, w.password("2")))
	w.want(401, w.login("boss", w.password("2")))

	first := w.want(200, w.login("boss", w.password("1")))
	if first.Data.Stage != "enroll_mfa" {
		t.Fatalf("an administrator got in without a second factor: %s", first.body)
	}
	w.want(401, w.call(first.cookie, "GET", "users", ""))
	secret := w.want(200, w.call(first.cookie, "GET", "auth/mfa", "")).Data.Secret
	w.want(401, w.verify(first.cookie, "000000x"))
	full := w.want(200, w.verify(first.cookie, code(secret, -1)))
	w.want(200, w.call(full.cookie, "GET", "users", ""))
	w.want(401, w.call(first.cookie, "GET", "auth/me", "")) // the short session is gone

	second := w.want(200, w.login("boss", w.password("1")))
	if second.Data.Stage != "verify_mfa" {
		t.Fatalf("stage %s", second.Data.Stage)
	}
	w.want(403, w.call(second.cookie, "GET", "auth/mfa", "")) // the secret is shown once
	w.want(401, w.verify(second.cookie, code(secret, -1)))    // a used code
	again := w.want(200, w.verify(second.cookie, code(secret, 0)))
	w.want(204, w.call(again.cookie, "POST", "auth/logout", ""))
	w.want(401, w.call(again.cookie, "GET", "auth/me", ""))
	w.want(200, w.call(full.cookie, "GET", "auth/me", ""))
}

func TestGuessingIsLimited(t *testing.T) {
	w := newWorld(t)
	w.signIn("target", identity.CustomerMember, w.org("a"))
	for _, name := range []string{"target", "nobody"} { // the answers must not differ
		for range 10 {
			w.want(401, w.login(name, "wrong"))
		}
		w.want(429, w.login(name, "wrong"))
	}
	w.want(429, w.login("target", w.password("target")))
	w.exec(`UPDATE login_attempts SET window_started_at = now() - interval '16 minutes' WHERE subject = $1`, "password:"+w.mail("target"))
	w.want(200, w.login("target", w.password("target")))

	_, _, secret := w.signIn("staff", identity.Finance, "")
	pending := w.want(200, w.login("staff", w.password("staff")))
	for range 5 {
		w.want(401, w.verify(pending.cookie, "nope"))
	}
	w.want(429, w.verify(pending.cookie, code(secret, 0)))
}

func TestCustomersManageOnlyTheirColleagues(t *testing.T) {
	w := newWorld(t)
	staffID, staff, _ := w.signIn("staff", identity.PlatformAdmin, "")
	adminID, admin, _ := w.signIn("admin-a", identity.CustomerAdmin, w.org("a"))
	memberID, member, _ := w.signIn("member-a", identity.CustomerMember, w.org("a"))
	strangerID, stranger, _ := w.signIn("admin-b", identity.CustomerAdmin, w.org("b"))

	list := w.want(200, w.call(admin, "GET", "users", "")).body
	if !strings.Contains(list, memberID) || strings.Contains(list, strangerID) || strings.Contains(list, staffID) {
		t.Errorf("customer A sees %s", list)
	}
	w.want(403, w.call(admin, "GET", "users?organizationId="+w.org("b"), ""))
	w.want(403, w.call(member, "GET", "users", ""))
	for _, target := range []string{strangerID, staffID, "user_unknown"} {
		for _, action := range []string{"disable", "enable", "reset-password", "reset-mfa", "role"} {
			w.want(404, w.call(admin, "POST", "users/"+target+"/"+action, `{"role":"customer_member"}`))
		}
	}
	for body, status := range map[string]int{
		`{"email":"x-%s@example.test","role":"platform_admin"}`:                                        403,
		`{"email":"x-%s@example.test","role":"finance"}`:                                               403,
		`{"email":"x-%s@example.test","role":"customer_member","organizationId":"` + w.org("b") + `"}`: 403,
		`{"email":"x-%s@example.test","role":"owner"}`:                                                 422,
		`{"email":"Name <x-%s@example.test>","role":"customer_member"}`:                                422,
		`{"email":"new-%s@example.test","role":"customer_member"}`:                                     201,
	} {
		w.want(status, w.call(admin, "POST", "users", strings.Replace(body, "%s", w.id, 1)))
	}
	w.want(409, w.call(admin, "POST", "users", fmt.Sprintf(`{"email":%q,"role":"customer_member"}`, w.mail("member-a"))))
	w.want(422, w.call(admin, "POST", "users/"+adminID+"/disable", ""))
	w.want(422, w.call(admin, "POST", "users/"+memberID+"/role", `{"role":"platform_admin"}`))
	w.want(200, w.call(stranger, "GET", "auth/me", "")) // untouched by all of the above

	// Every change ends the person's sessions at once.
	w.want(200, w.call(admin, "POST", "users/"+memberID+"/role", `{"role":"customer_admin"}`))
	w.want(401, w.call(member, "GET", "auth/me", ""))
	if stage := w.want(200, w.login("member-a", w.password("member-a"))).Data.Stage; stage != "enroll_mfa" {
		t.Errorf("a new administrator must enroll, got %s", stage)
	}
	w.want(200, w.call(admin, "POST", "users/"+memberID+"/disable", ""))
	w.want(401, w.login("member-a", w.password("member-a")))
	w.want(200, w.call(admin, "POST", "users/"+memberID+"/enable", ""))
	reset := w.want(200, w.call(staff, "POST", "users/"+memberID+"/reset-password", ""))
	w.want(401, w.login("member-a", w.password("member-a")))
	w.want(204, w.setPassword(reset.PasswordToken, w.password("new")))
	w.want(200, w.login("member-a", w.password("new")))

	w.exec(`UPDATE organizations SET status = 'suspended' WHERE id = $1`, w.org("b"))
	w.want(401, w.call(stranger, "GET", "auth/me", ""))
	w.want(401, w.login("admin-b", w.password("admin-b")))
}

func TestChangePassword(t *testing.T) {
	w := newWorld(t)
	_, here, _ := w.signIn("me", identity.CustomerMember, w.org("a"))
	elsewhere := w.want(200, w.login("me", w.password("me"))).cookie
	body := `{"currentPassword":%q,"newPassword":%q}`
	w.want(422, w.call(here, "POST", "auth/change-password", fmt.Sprintf(body, "wrong", w.password("2"))))
	w.want(204, w.call(here, "POST", "auth/change-password", fmt.Sprintf(body, w.password("me"), w.password("2"))))
	w.want(200, w.call(here, "GET", "auth/me", ""))
	w.want(401, w.call(elsewhere, "GET", "auth/me", ""))
	w.want(401, w.login("me", w.password("me")))
	w.want(200, w.login("me", w.password("2")))
}

func TestSessionsExpire(t *testing.T) {
	w := newWorld(t)
	id, cookie, _ := w.signIn("idle", identity.CustomerMember, w.org("a"))
	w.exec(`UPDATE user_sessions SET last_seen_at = now() - interval '121 minutes' WHERE user_id = $1`, id)
	w.want(401, w.call(cookie, "GET", "auth/me", ""))
	cookie = w.want(200, w.login("idle", w.password("idle"))).cookie
	w.exec(`UPDATE user_sessions SET expires_at = now() WHERE user_id = $1`, id)
	w.want(401, w.call(cookie, "GET", "auth/me", ""))

	var stored int
	if err := w.pool.QueryRow(t.Context(), `SELECT count(*) FROM auth_events WHERE user_id = $1 AND event = 'login'`, id).Scan(&stored); err != nil || stored != 2 {
		t.Errorf("%d sign-ins recorded, %v", stored, err)
	}
	if _, err := w.pool.Exec(t.Context(), `DELETE FROM auth_events WHERE user_id = $1`, id); err == nil {
		t.Error("sign-in history can be deleted")
	}
}
