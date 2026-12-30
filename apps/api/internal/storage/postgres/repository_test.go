package postgres

import (
	"os"
	"strings"
	"testing"

	"github.com/topoai/aethergate/apps/api/internal/platform"
	"github.com/topoai/aethergate/internal/ledger"
)

func openTest(t *testing.T) *Repository {
	t.Helper()
	url := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("AETHERGATE_TEST_DATABASE_URL is not set")
	}
	repository, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repository.Close)
	return repository
}

func TestAuditChainSurvivesTheDatabase(t *testing.T) {
	repository := openTest(t)
	organization, err := platform.NewService(repository).CreateOrganization(t.Context(), platform.CreateOrganizationInput{Name: "Audit " + ledger.NewID("")})
	if err != nil {
		t.Fatal(err)
	}
	audit := platform.NewAuditService(repository)
	for _, action := range []string{"first", "second", "third"} {
		if _, err := audit.Append(t.Context(), platform.AppendAuditEventInput{OrganizationID: organization.ID, ActorID: "a", ActorEmail: "a@example.test",
			Action: action, ResourceType: "test", ResourceID: "r", Outcome: "success", RiskLevel: "low", IPAddress: "192.0.2.7",
			AfterState: map[string]any{"amount": 12.5, "name": "名字", "models": []string{"m"}}}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := audit.Verify(t.Context(), organization.ID)
	if err != nil || !result.Valid || result.EventCount != 3 {
		t.Errorf("%+v %v", result, err)
	}
}

func TestRevokingAKeyReturnsIt(t *testing.T) {
	repository := openTest(t)
	service := platform.NewService(repository)
	suffix := strings.ToLower(ledger.NewID(""))
	organization, err := service.CreateOrganization(t.Context(), platform.CreateOrganizationInput{Name: "Keys " + suffix})
	if err != nil {
		t.Fatal(err)
	}
	model := platform.Model{ID: "m-" + suffix, Provider: "p", DisplayName: "M", Status: "active", ContextWindow: 1, MaxOutputTokens: 1, Regions: []string{}}
	if _, err := repository.UpsertModel(t.Context(), model); err != nil {
		t.Fatal(err)
	}
	created, err := service.CreateAPIKey(t.Context(), platform.CreateAPIKeyInput{OrganizationID: organization.ID, Name: "k", Project: "p", Models: []string{model.ID}})
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := service.RevokeAPIKey(t.Context(), created.Record.ID, "a@example.test")
	if err != nil || revoked.Status != "revoked" {
		t.Errorf("%+v %v", revoked, err)
	}
}

// Every jsonb column takes a real write, because the memory repository cannot
// show what PostgreSQL refuses.
func TestJSONColumnsAreWritten(t *testing.T) {
	repository, ctx := openTest(t), t.Context()
	created, err := platform.NewService(repository).CreateOrganization(ctx, platform.CreateOrganizationInput{Name: "JSON " + ledger.NewID("")})
	if err != nil {
		t.Fatal(err)
	}
	organization, filters := created.ID, map[string]string{"project": "名字"}
	alert, err := platform.NewAlertService(repository).Create(ctx, platform.CreateAlertInput{OrganizationID: organization, Name: "a", Metric: "tokens", Operator: "gte",
		Threshold: 1, Window: "5m", Severity: "warning", Channels: []string{"in_app"}, Filters: filters})
	if err != nil || alert.Filters["project"] != "名字" {
		t.Errorf("alert: %+v %v", alert, err)
	}
	if _, err := platform.NewWebhookService(repository).Create(ctx, platform.CreateWebhookInput{OrganizationID: organization, Name: "w", Destination: "https://example.com/w",
		Events: []string{"request.completed"}, SampleRate: 25, PropertyFilters: []platform.WebhookPropertyFilter{{Key: "project", Value: "p"}}}); err != nil {
		t.Errorf("webhook: %v", err)
	}
	if _, err := platform.NewReportService(repository).Create(ctx, platform.CreateReportInput{OrganizationID: organization, Name: "r", Template: "reliability", Status: "active",
		Frequency: "weekly", DayOfWeek: "monday", LocalTime: "10:00", Timezone: "UTC", Formats: []string{"csv"}, Filters: filters,
		Recipients: []platform.ReportRecipient{{Channel: "email", Target: "ops@example.test"}}}); err != nil {
		t.Errorf("report: %v", err)
	}
	notifications := platform.NewNotificationService(repository)
	if _, err := notifications.UpsertPreference(ctx, platform.UpsertNotificationPreferenceInput{OrganizationID: organization, RecipientID: "p@example.test", DigestFrequency: "realtime",
		MinimumSeverity: "info", Timezone: "UTC", QuietStart: "22:00", QuietEnd: "08:00", Destinations: []platform.NotificationDestination{{Channel: "in_app", Target: "self"}},
		CategoryChannels: map[string][]string{"alert": {"in_app"}}}); err != nil {
		t.Errorf("notification preference: %v", err)
	}
	if _, err := notifications.CreatePolicy(ctx, platform.CreateNotificationEscalationPolicyInput{OrganizationID: organization, Name: "n", Status: "active", Categories: []string{"alert"},
		MinimumSeverity: "critical", AcknowledgeWithinMinutes: 5, RepeatEveryMinutes: 10, MaxEscalations: 3,
		Routes: []platform.NotificationEscalationRoute{{Level: 1, Channel: "email", Target: "ops@example.test"}}}); err != nil {
		t.Errorf("notification policy: %v", err)
	}
	if _, err := platform.NewAuditService(repository).QueueExport(ctx, platform.QueueAuditExportInput{OrganizationID: organization, RequestedBy: "a", Format: "csv", Filters: filters,
		PeriodStart: "2026-01-01T00:00:00Z", PeriodEnd: "2026-02-01T00:00:00Z"}); err != nil {
		t.Errorf("audit export: %v", err)
	}
}
