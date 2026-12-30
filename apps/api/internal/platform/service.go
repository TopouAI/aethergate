package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

type Service struct {
	repository Repository
	now        func() time.Time
}

var nonSlugCharacter = regexp.MustCompile(`[^a-z0-9]+`)

func NewService(repository Repository) *Service {
	return &Service{repository: repository, now: time.Now}
}

func (s *Service) ListOrganizations(ctx context.Context, filter OrganizationFilter) ([]Organization, error) {
	filter.Query = strings.TrimSpace(filter.Query)
	filter.Status = strings.TrimSpace(filter.Status)
	return s.repository.ListOrganizations(ctx, filter)
}

func (s *Service) GetOrganization(ctx context.Context, id string) (Organization, error) {
	return s.repository.GetOrganization(ctx, strings.TrimSpace(id))
}

func (s *Service) CreateOrganization(ctx context.Context, input CreateOrganizationInput) (Organization, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" {
		return Organization{}, &ValidationError{Code: "name_required", Message: "Organization name is required."}
	}
	if input.Plan == "" {
		input.Plan = "Evaluation"
	}
	if input.Region == "" {
		input.Region = "Singapore"
	}
	if input.Owner == "" {
		input.Owner = "holden@topoai.dev"
	}
	slug, err := chooseSlug(input.Slug, input.Name)
	if err != nil {
		return Organization{}, err
	}
	id, err := randomIdentifier("org_", 8)
	if err != nil {
		return Organization{}, err
	}
	return s.repository.CreateOrganization(ctx, Organization{
		ID: id, Name: input.Name, Slug: slug, Status: "provisioning", Plan: input.Plan,
		Region: input.Region, Members: 1, Owner: input.Owner, CreatedAt: s.now().UTC(), CreatedByAgent: input.CreatedByAgent,
	})
}

func (s *Service) ListAPIKeys(ctx context.Context, filter APIKeyFilter) ([]APIKey, error) {
	filter.Query = strings.TrimSpace(filter.Query)
	filter.Status = strings.TrimSpace(filter.Status)
	return s.repository.ListAPIKeys(ctx, filter)
}

func (s *Service) CreateAPIKey(ctx context.Context, input CreateAPIKeyInput) (CreatedAPIKey, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Project = strings.TrimSpace(input.Project)
	input.Models = slices.DeleteFunc(slices.Clone(input.Models), func(model string) bool { return strings.TrimSpace(model) == "" })
	slices.Sort(input.Models)
	input.Models = slices.Compact(input.Models)
	if input.Name == "" || input.Project == "" || len(input.Models) == 0 {
		return CreatedAPIKey{}, &ValidationError{Code: "key_scope_required", Message: "Name, project, and at least one model are required."}
	}
	if input.OrganizationID == "" {
		input.OrganizationID = "org_topoai"
	}
	if input.RPM <= 0 {
		input.RPM = 300
	}
	if input.TPM <= 0 {
		input.TPM = input.RPM * 2_000
	}
	if input.CreatedBy == "" {
		input.CreatedBy = "holden@topoai.dev"
	}
	expiresAt, err := parseExpiration(input.ExpiresAt)
	if err != nil {
		return CreatedAPIKey{}, &ValidationError{Code: "invalid_expiration", Message: "Expiration must be an RFC 3339 timestamp or YYYY-MM-DD date."}
	}

	id, err := randomIdentifier("key_", 12)
	if err != nil {
		return CreatedAPIKey{}, err
	}
	created, err := withNewSecret(func(secret, prefix string, digest [32]byte) (APIKey, error) {
		return s.repository.CreateAPIKey(ctx, APIKey{
			ID: id, Organization: input.OrganizationID, Name: input.Name, Prefix: prefix,
			ProjectID: input.ProjectID, Project: input.Project, Status: "active", Models: slices.Clone(input.Models),
			RPM: input.RPM, TPM: input.TPM, CreatedBy: input.CreatedBy, CreatedAt: s.now().UTC(),
			ExpiresAt: expiresAt, SecretIssued: !input.WithoutSecret, SecretDigest: digest,
		})
	})
	if input.WithoutSecret {
		created.Secret = "" // nobody ever sees this one, so it cannot be used
	}
	return created, err
}

// CollectAPIKeySecret returns the secret of a key that was created without
// one. It works once per key.
func (s *Service) CollectAPIKeySecret(ctx context.Context, id string) (CreatedAPIKey, error) {
	return withNewSecret(func(secret, prefix string, digest [32]byte) (APIKey, error) {
		return s.repository.IssueAPIKeySecret(ctx, id, prefix, digest)
	})
}

// withNewSecret tries again when another key already has the same visible
// prefix, which has only four random characters.
func withNewSecret(store func(secret, prefix string, digest [32]byte) (APIKey, error)) (CreatedAPIKey, error) {
	for attempt := 1; ; attempt++ {
		randomBytes := make([]byte, 32)
		if _, err := rand.Read(randomBytes); err != nil {
			return CreatedAPIKey{}, err
		}
		secret := "ag_live_" + base64.RawURLEncoding.EncodeToString(randomBytes)
		record, err := store(secret, secret[:12], sha256.Sum256([]byte(secret)))
		if err == nil {
			return CreatedAPIKey{Record: record, Secret: secret}, nil
		}
		if !errors.Is(err, ErrConflict) || attempt == 5 {
			return CreatedAPIKey{}, err
		}
	}
}

func (s *Service) RevokeAPIKey(ctx context.Context, id, actor string) (APIKey, error) {
	if actor == "" {
		actor = "holden@topoai.dev"
	}
	return s.repository.RevokeAPIKey(ctx, strings.TrimSpace(id), actor, s.now().UTC())
}

// chooseSlug derives the slug from the name unless one is given. A name such
// as a Chinese one loses characters on the way, so a short hash of it is added:
// different names stay different, and the same name still collides with itself.
func chooseSlug(given, name string) (string, error) {
	if strings.TrimSpace(given) != "" {
		if slug := normalizeSlug(given); slug != "" {
			return slug, nil
		}
		return "", &ValidationError{Code: "slug_invalid", Message: "A slug needs letters from a to z or digits."}
	}
	slug := normalizeSlug(name)
	if strings.ContainsFunc(name, func(char rune) bool {
		return char > unicode.MaxASCII && (unicode.IsLetter(char) || unicode.IsDigit(char))
	}) {
		sum := sha256.Sum256([]byte(strings.ToLower(name)))
		slug = strings.Trim(slug+"-"+hex.EncodeToString(sum[:4]), "-")
	}
	if slug == "" {
		return "", &ValidationError{Code: "slug_required", Message: "The name needs at least one letter or digit."}
	}
	return slug, nil
}

func normalizeSlug(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = nonSlugCharacter.ReplaceAllString(value, "-")
	return strings.Trim(value, "-")
}

func randomIdentifier(prefix string, byteCount int) (string, error) {
	value := make([]byte, byteCount)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return prefix + strings.ToUpper(base64.RawURLEncoding.EncodeToString(value)), nil
}

func parseExpiration(value *string) (*time.Time, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		parsed = parsed.UTC()
		return &parsed, nil
	}
	parsed, err := time.Parse(time.DateOnly, trimmed)
	if err != nil {
		return nil, err
	}
	parsed = parsed.UTC()
	return &parsed, nil
}
