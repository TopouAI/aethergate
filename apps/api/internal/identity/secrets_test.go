package identity

import (
	"testing"
	"time"
)

// The SHA-1 vectors of RFC 6238, cut to six digits.
func TestTOTPMatchesRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := totpCode(secret, unix/totpPeriod); got != want {
			t.Errorf("at %d: %s, want %s", unix, got, want)
		}
	}
	now := time.Unix(1111111109, 0)
	for offset, want := range map[time.Duration]bool{0: true, -30 * time.Second: true, 30 * time.Second: true, 90 * time.Second: false, -90 * time.Second: false} {
		if _, ok := matchTOTP(secret, totpCode(secret, now.Add(offset).Unix()/totpPeriod), now); ok != want {
			t.Errorf("a code from %s away: accepted=%v", offset, ok)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	hash := hashPassword("correct horse battery")
	if !verifyPassword(hash, "correct horse battery") || verifyPassword(hash, "correct horse batterz") {
		t.Fatal("password check is wrong")
	}
	if hash == hashPassword("correct horse battery") {
		t.Fatal("hashes must be salted")
	}
	for _, broken := range []string{"", "$argon2id$v=19$m=1,t=0,p=0$AA$AA", "$argon2id$v=19$m=1,t=1,p=1$AA$", "plain"} {
		if verifyPassword(broken, "") {
			t.Errorf("%q accepted", broken)
		}
	}
}

func TestSealedSecretBelongsToOneUser(t *testing.T) {
	key := make([]byte, 32)
	sealed, err := seal(key, []byte("secret"), "user_a")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := open(key, sealed, "user_a"); err != nil || string(plain) != "secret" {
		t.Fatalf("%q %v", plain, err)
	}
	if _, err := open(key, sealed, "user_b"); err == nil {
		t.Fatal("another user's row opened the secret")
	}
}

func TestRoles(t *testing.T) {
	for role := range permissions {
		stray := Principal{Role: role}
		if role.IsCustomer() && stray.Can(UsageRead) {
			t.Errorf("%s without an organization may read", role)
		}
		if role.IsCustomer() {
			member := Principal{Role: role, OrganizationID: "org"}
			for _, forbidden := range []Permission{PlatformManage, OrganizationsRead, BillingWrite} {
				if member.Can(forbidden) {
					t.Errorf("%s has %s", role, forbidden)
				}
			}
		}
	}
	if (Principal{Role: "owner"}).Can(UsageRead) {
		t.Error("unknown roles must have no permission")
	}
}
