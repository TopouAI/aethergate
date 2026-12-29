package ledger_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/topoai/aethergate/internal/ledger"
)

const million = 1_000_000

// fixture is a fresh customer with a key and a priced model. The same tests run
// against memory and, when AETHERGATE_TEST_DATABASE_URL is set, PostgreSQL.
type fixture struct {
	store  ledger.Store
	caller ledger.Caller
	digest [32]byte
	model  string
	expire func(requestID string)
	exec   func(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func eachStore(t *testing.T, test func(*testing.T, fixture)) {
	t.Run("memory", func(t *testing.T) {
		store := ledger.NewMemory()
		f := fixture{store: store, model: "m", digest: sha256.Sum256([]byte("k"))}
		f.caller = ledger.Caller{APIKeyID: "key", OrganizationID: "org", RPM: 1000, TPM: million, Models: []string{"m"}}
		store.AddModel(ledger.Model{ID: "m", ContextWindow: 1000, MaxOutputTokens: 100})
		store.AddCaller(f.digest, f.caller)
		test(t, f)
	})
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("AETHERGATE_TEST_DATABASE_URL")
		if url == "" {
			t.Skip("AETHERGATE_TEST_DATABASE_URL is not set")
		}
		ctx := t.Context()
		store, err := ledger.OpenPostgres(ctx, url, 20)
		must(t, err)
		t.Cleanup(store.Close)
		pool, err := pgxpool.New(ctx, url)
		must(t, err)
		t.Cleanup(pool.Close)
		id := ledger.NewID("")
		f := fixture{store: store, model: "m_" + id}
		_, _ = rand.Read(f.digest[:])
		f.caller = ledger.Caller{APIKeyID: "key_" + id, OrganizationID: "org_" + id, RPM: 1000, TPM: million, Models: []string{f.model}}
		exec := func(sql string, arguments ...any) {
			t.Helper()
			_, err := pool.Exec(ctx, sql, arguments...)
			must(t, err)
		}
		exec(`INSERT INTO organizations (id, name, slug, status, region, owner_email) VALUES ($1, 'Test', lower($2), 'active', 'cn', 't@example.test')`, f.caller.OrganizationID, id)
		exec(`INSERT INTO models (id, provider, display_name, context_window, max_output_tokens) VALUES ($1, 'test', 'Test', 1000, 100)`, f.model)
		exec(`INSERT INTO api_keys (id, organization_id, project_name, name, prefix, secret_digest, rpm, tpm, created_by) VALUES ($1, $2, 'p', 'k', $1, $3, 1000, 1000000, 'test')`, f.caller.APIKeyID, f.caller.OrganizationID, f.digest[:])
		exec(`INSERT INTO api_key_models VALUES ($1, $2)`, f.caller.APIKeyID, f.model)
		f.expire = func(requestID string) {
			exec(`UPDATE gateway_requests SET expires_at = now() - interval '1 second' WHERE id = $1`, requestID)
		}
		f.exec = pool.Exec
		test(t, f)
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f fixture) price(t *testing.T, input, cached, output int64) {
	t.Helper()
	_, err := f.store.SetPrice(t.Context(), ledger.Price{ModelID: f.model, InputMicrosPerMillion: input, CachedInputMicrosPerMillion: cached, OutputMicrosPerMillion: output, CreatedBy: "test"})
	must(t, err)
}

func (f fixture) topup(t *testing.T, micros int64) {
	t.Helper()
	_, err := f.store.Post(t.Context(), ledger.PostInput{OrganizationID: f.caller.OrganizationID, Kind: ledger.KindTopup, AmountMicros: micros, IdempotencyKey: ledger.NewID(""), CreatedBy: "test"})
	must(t, err)
}

func (f fixture) reserve(ctx context.Context, input, output int64) (ledger.Reservation, error) {
	return f.store.Reserve(ctx, ledger.ReserveInput{RequestID: ledger.NewID("req_"), Caller: f.caller, ModelID: f.model, MaxInputTokens: input, MaxOutputTokens: output, TTL: time.Minute})
}

func (f fixture) account(t *testing.T) ledger.Account {
	t.Helper()
	accounts, err := f.store.Accounts(t.Context())
	must(t, err)
	for _, account := range accounts {
		if account.OrganizationID == f.caller.OrganizationID {
			return account
		}
	}
	t.Fatal("account not found")
	return ledger.Account{}
}

// check verifies the cached balance and that it equals the sum of all entries.
func (f fixture) check(t *testing.T, balance, held int64) {
	t.Helper()
	account := f.account(t)
	if account.BalanceMicros != balance || account.HeldMicros != held || account.AvailableMicros != balance-held {
		t.Fatalf("balance %d held %d, want %d and %d", account.BalanceMicros, account.HeldMicros, balance, held)
	}
	entries, err := f.store.Entries(t.Context(), f.caller.OrganizationID, 500)
	must(t, err)
	var sum int64
	for _, entry := range entries {
		sum += entry.AmountMicros
	}
	if sum != balance {
		t.Fatalf("entries sum to %d but the balance is %d", sum, balance)
	}
}

func TestReserveAndSettle(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		f.price(t, 2*million, million/2, 8*million) // 2, 0.5 and 8 micros per token
		f.topup(t, 10_000)
		reservation, err := f.reserve(t.Context(), 1000, 100)
		must(t, err)
		f.check(t, 10_000, 2_800)

		f.price(t, 99*million, 99*million, 99*million) // must not affect the open request
		usage := ledger.Usage{InputTokens: 100, CachedInputTokens: 40, OutputTokens: 10, ReasoningTokens: 4}
		for range 3 { // retries charge once
			settled, err := f.store.Settle(t.Context(), reservation.RequestID, usage, ledger.Timing{Latency: time.Second}, "edge")
			must(t, err)
			if settled.ChargeMicros != 60*2+20+80 || settled.Usage != usage || settled.LatencyMS != 1000 {
				t.Fatalf("unexpected settlement %+v", settled)
			}
		}
		f.check(t, 10_000-220, 0)
		if _, err := f.store.Release(t.Context(), reservation.RequestID, "late", ledger.Timing{}); !errors.Is(err, ledger.ErrNotOpen) {
			t.Fatalf("released a settled request: %v", err)
		}
		usage.OutputTokens++
		if _, err := f.store.Settle(t.Context(), reservation.RequestID, usage, ledger.Timing{}, "edge"); !errors.Is(err, ledger.ErrNotOpen) {
			t.Fatalf("settled twice with different usage: %v", err)
		}
	})
}

func TestReleaseReviewAndRefund(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		f.price(t, million, million, million)
		f.topup(t, 1_000)
		released, err := f.reserve(t.Context(), 100, 100)
		must(t, err)
		for range 2 {
			_, err = f.store.Release(t.Context(), released.RequestID, "failed", ledger.Timing{})
			must(t, err)
		}
		f.check(t, 1_000, 0)

		reviewed, err := f.reserve(t.Context(), 100, 100)
		must(t, err)
		_, err = f.store.MarkForReview(t.Context(), reviewed.RequestID, "usage_missing", ledger.Timing{})
		must(t, err)
		f.check(t, 1_000, 200)
		_, err = f.store.Settle(t.Context(), reviewed.RequestID, ledger.Usage{InputTokens: 50, OutputTokens: 50}, ledger.Timing{}, "operator")
		must(t, err)
		f.check(t, 900, 0)

		refund := ledger.PostInput{OrganizationID: f.caller.OrganizationID, Kind: ledger.KindRefund, AmountMicros: 60, RequestID: &reviewed.RequestID, IdempotencyKey: "r1", CreatedBy: "operator"}
		for range 2 {
			_, err = f.store.Post(t.Context(), refund)
			must(t, err)
		}
		f.check(t, 960, 0)
		refund.AmountMicros = 61
		if _, err = f.store.Post(t.Context(), refund); !errors.Is(err, ledger.ErrIdempotencyConflict) {
			t.Fatalf("reused idempotency key: %v", err)
		}
		refund.IdempotencyKey = "r2"
		if _, err = f.store.Post(t.Context(), refund); !errors.Is(err, ledger.ErrInvalid) {
			t.Fatalf("refunded more than was charged: %v", err)
		}
	})
}

func TestConcurrentReservationsCannotOverspend(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		f.price(t, million, million, million)
		f.topup(t, 1_000)
		var accepted, refused atomic.Int64
		var wait sync.WaitGroup
		for range 60 {
			wait.Go(func() {
				reservation, err := f.reserve(t.Context(), 50, 50)
				switch {
				case errors.Is(err, ledger.ErrInsufficientBalance):
					refused.Add(1)
				case err != nil:
					t.Error(err)
				default:
					accepted.Add(1)
					// Duplicate settlements race too.
					var inner sync.WaitGroup
					for range 2 {
						inner.Go(func() {
							if _, err := f.store.Settle(context.Background(), reservation.RequestID, ledger.Usage{InputTokens: 50, OutputTokens: 50}, ledger.Timing{}, "edge"); err != nil {
								t.Error(err)
							}
						})
					}
					inner.Wait()
				}
			})
		}
		wait.Wait()
		if accepted.Load() != 10 || refused.Load() != 50 {
			t.Fatalf("accepted %d, refused %d", accepted.Load(), refused.Load())
		}
		f.check(t, 0, 0)
	})
}

func TestReserveRefusals(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		if _, err := f.reserve(t.Context(), 1, 1); !errors.Is(err, ledger.ErrNoAccount) {
			t.Fatalf("no account: %v", err)
		}
		f.topup(t, 1_000)
		other := f
		other.model = "unpriced"
		if _, err := other.reserve(t.Context(), 1, 1); !errors.Is(err, ledger.ErrNoPrice) {
			t.Fatalf("no price: %v", err)
		}
		f.price(t, million, million, million)
		limited := f
		limited.caller.RPM = 1
		_, err := limited.reserve(t.Context(), 1, 1)
		must(t, err)
		if _, err := limited.reserve(t.Context(), 1, 1); !errors.Is(err, ledger.ErrRateLimited) {
			t.Fatalf("over RPM: %v", err)
		}
	})
}

func TestContractPriceAndAuthentication(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		f.topup(t, million)
		_, err := f.store.SetPrice(t.Context(), ledger.Price{ModelID: f.model, OrganizationID: &f.caller.OrganizationID, InputMicrosPerMillion: 7 * million, CreatedBy: "t"})
		must(t, err)
		f.price(t, 9*million, 9*million, 9*million)
		reservation, err := f.reserve(t.Context(), 1, 0)
		must(t, err)
		if reservation.HoldMicros != 7 {
			t.Fatalf("the contract price was not used: hold %d", reservation.HoldMicros)
		}
		caller, err := f.store.Authenticate(t.Context(), f.digest)
		must(t, err)
		if caller.OrganizationID != f.caller.OrganizationID || !caller.Allows(f.model) || caller.Allows("x") {
			t.Fatalf("unexpected caller %+v", caller)
		}
		if _, err := f.store.Authenticate(t.Context(), [32]byte{1}); !errors.Is(err, ledger.ErrNotFound) {
			t.Fatalf("unknown key: %v", err)
		}
	})
}

func TestExpiredReservationsKeepTheirHold(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		if f.expire == nil {
			t.Skip("needs a database clock")
		}
		f.price(t, million, million, million)
		f.topup(t, 1_000)
		reservation, err := f.reserve(t.Context(), 100, 0)
		must(t, err)
		f.expire(reservation.RequestID)
		_, err = f.store.ExpireStale(t.Context())
		must(t, err)
		requests, err := f.store.Requests(t.Context(), f.caller.OrganizationID, ledger.StatusNeedsReview, 10)
		must(t, err)
		if len(requests) != 1 || requests[0].Reason != "expired" {
			t.Fatalf("unexpected review list %+v", requests)
		}
		if f.account(t).HeldMicros != 100 {
			t.Fatal("the hold was freed without review")
		}
	})
}

func TestCost(t *testing.T) {
	price := ledger.Price{InputMicrosPerMillion: 1, CachedInputMicrosPerMillion: 0, OutputMicrosPerMillion: 0}
	if got := price.Cost(ledger.Usage{InputTokens: 1}); got != 1 {
		t.Errorf("a fraction must round up, got %d", got)
	}
	if got := price.Cost(ledger.Usage{InputTokens: 5, CachedInputTokens: 5}); got != 0 {
		t.Errorf("fully cached and free, got %d", got)
	}
	price.OutputMicrosPerMillion = math.MaxInt64
	if got := price.Cost(ledger.Usage{OutputTokens: math.MaxInt64}); got != math.MaxInt64 {
		t.Errorf("overflow must saturate, got %d", got)
	}
}

func TestHistoryIsImmutable(t *testing.T) {
	eachStore(t, func(t *testing.T, f fixture) {
		if f.exec == nil {
			t.Skip("enforced by the database")
		}
		f.price(t, 1, 1, 1)
		f.topup(t, 1)
		for _, sql := range []string{"UPDATE ledger_entries SET amount_micros = 5", "DELETE FROM ledger_entries", "TRUNCATE ledger_entries", "UPDATE model_prices SET created_by = 'x'"} {
			if _, err := f.exec(t.Context(), sql); err == nil {
				t.Errorf("%s was allowed", sql)
			}
		}
	})
}
