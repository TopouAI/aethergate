// Package ledger owns customer money: balances, holds, prices and the
// append-only entries behind them. Both the control-plane API and the edge use
// it. It knows nothing about HTTP or about the forwarding engine.
package ledger

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"math"
	"math/bits"
	"time"
)

var (
	ErrInsufficientBalance = errors.New("insufficient balance")
	ErrNoAccount           = errors.New("organization has no ledger account")
	ErrNoPrice             = errors.New("model has no effective price")
	ErrNotFound            = errors.New("not found")
	ErrNotOpen             = errors.New("request is already closed with a different outcome")
	ErrIdempotencyConflict = errors.New("idempotency key was already used for a different entry")
	ErrInvalid             = errors.New("invalid ledger input")
	ErrRateLimited         = errors.New("rate limit exceeded")
)

const (
	StatusReserved    = "reserved"
	StatusSettled     = "settled"
	StatusReleased    = "released"
	StatusNeedsReview = "needs_review"

	KindTopup      = "topup"
	KindCharge     = "charge"
	KindRefund     = "refund"
	KindAdjustment = "adjustment"
)

type Account struct {
	OrganizationID   string `json:"organizationId"`
	OrganizationName string `json:"organizationName"`
	Currency         string `json:"currency"`
	BalanceMicros    int64  `json:"balanceMicros"`
	HeldMicros       int64  `json:"heldMicros"`
	AvailableMicros  int64  `json:"availableMicros"`
}

type Price struct {
	ID                          string    `json:"id"`
	ModelID                     string    `json:"modelId"`
	OrganizationID              *string   `json:"organizationId"`
	Currency                    string    `json:"currency"`
	InputMicrosPerMillion       int64     `json:"inputMicrosPerMillion"`
	CachedInputMicrosPerMillion int64     `json:"cachedInputMicrosPerMillion"`
	OutputMicrosPerMillion      int64     `json:"outputMicrosPerMillion"`
	EffectiveFrom               time.Time `json:"effectiveFrom"`
	CreatedBy                   string    `json:"createdBy"`
}

type Entry struct {
	ID                 string    `json:"id"`
	OrganizationID     string    `json:"organizationId"`
	Kind               string    `json:"kind"`
	AmountMicros       int64     `json:"amountMicros"`
	BalanceAfterMicros int64     `json:"balanceAfterMicros"`
	RequestID          *string   `json:"requestId"`
	IdempotencyKey     string    `json:"idempotencyKey"`
	Note               string    `json:"note"`
	CreatedBy          string    `json:"createdBy"`
	CreatedAt          time.Time `json:"createdAt"`
}

// Usage follows the OpenAI convention: InputTokens includes CachedInputTokens
// and OutputTokens includes ReasoningTokens.
type Usage struct {
	InputTokens       int64 `json:"inputTokens"`
	CachedInputTokens int64 `json:"cachedInputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	ReasoningTokens   int64 `json:"reasoningTokens"`
}

func (u Usage) Valid() bool {
	return u.InputTokens >= 0 && u.OutputTokens >= 0 &&
		u.CachedInputTokens >= 0 && u.CachedInputTokens <= u.InputTokens &&
		u.ReasoningTokens >= 0 && u.ReasoningTokens <= u.OutputTokens
}

type Request struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organizationId"`
	APIKeyID       string `json:"apiKeyId"`
	ModelID        string `json:"modelId"`
	PriceID        string `json:"priceId"`
	Stream         bool   `json:"stream"`
	Status         string `json:"status"`
	HoldMicros     int64  `json:"holdMicros"`
	ChargeMicros   int64  `json:"chargeMicros"`
	Usage
	Reason       string     `json:"reason"`
	LatencyMS    int64      `json:"latencyMs"`
	FirstTokenMS int64      `json:"firstTokenMs"`
	CreatedAt    time.Time  `json:"createdAt"`
	FinishedAt   *time.Time `json:"finishedAt"`
}

// Caller is an authenticated customer key.
type Caller struct {
	APIKeyID       string
	OrganizationID string
	RPM            int64
	TPM            int64
	Models         []string
}

func (c Caller) Allows(model string) bool {
	for _, allowed := range c.Models {
		if allowed == model {
			return true
		}
	}
	return false
}

// Model is the part of the catalog the edge needs.
type Model struct {
	ID              string
	Provider        string
	ContextWindow   int64
	MaxOutputTokens int64
	// ModelDock is ModelDock's own name for the model. Empty means that the
	// model runs on our own engine and its requests stay on our servers.
	ModelDock string
	// Paused is set while ModelDock is turned off or not connected.
	Paused bool
}

type ReserveInput struct {
	RequestID       string
	Caller          Caller
	ModelID         string
	Stream          bool
	MaxInputTokens  int64
	MaxOutputTokens int64
	TTL             time.Duration
}

type Reservation struct {
	RequestID  string
	Price      Price
	HoldMicros int64
}

type Timing struct {
	Latency    time.Duration
	FirstToken time.Duration
}

type PostInput struct {
	OrganizationID string
	Currency       string // only used when the account does not exist yet
	Kind           string // topup, refund or adjustment
	AmountMicros   int64
	RequestID      *string
	IdempotencyKey string
	Note           string
	CreatedBy      string
}

// Store is implemented by Postgres (production) and Memory (tests, demo).
type Store interface {
	Ping(context.Context) error
	Authenticate(ctx context.Context, digest [32]byte) (Caller, error)
	Models(ctx context.Context, ids []string) ([]Model, error)

	// Reserve atomically checks the key's rate limits and the available
	// balance, then holds the largest amount the request could cost.
	Reserve(context.Context, ReserveInput) (Reservation, error)
	// Settle charges actual usage and frees the hold. Repeating it with the
	// same outcome is a no-op, so callers may retry safely.
	Settle(ctx context.Context, requestID string, usage Usage, timing Timing, actor string) (Request, error)
	// Release frees the hold without charging.
	Release(ctx context.Context, requestID, reason string, timing Timing) (Request, error)
	// MarkForReview keeps the hold until an operator settles or releases it.
	MarkForReview(ctx context.Context, requestID, reason string, timing Timing) (Request, error)
	// ExpireStale moves reservations that outlived their TTL to review.
	ExpireStale(ctx context.Context) (int64, error)

	Post(context.Context, PostInput) (Entry, error)
	SetPrice(context.Context, Price) (Price, error)
	Accounts(context.Context) ([]Account, error)
	Entries(ctx context.Context, organizationID string, limit int) ([]Entry, error)
	Requests(ctx context.Context, organizationID, status string, limit int) ([]Request, error)
	Prices(context.Context) ([]Price, error)
}

// Cost prices usage in micros, rounding the total up once. It saturates rather
// than overflowing, so an absurd hold fails the balance check.
func (p Price) Cost(u Usage) int64 {
	var hi, lo uint64
	add := func(tokens, price int64) {
		if tokens <= 0 || price <= 0 {
			return
		}
		h, l := bits.Mul64(uint64(tokens), uint64(price))
		var carry uint64
		lo, carry = bits.Add64(lo, l, 0)
		hi, _ = bits.Add64(hi, h, carry)
	}
	add(u.InputTokens-u.CachedInputTokens, p.InputMicrosPerMillion)
	add(u.CachedInputTokens, p.CachedInputMicrosPerMillion)
	add(u.OutputTokens, p.OutputMicrosPerMillion)
	const million = 1_000_000
	if hi >= million {
		return math.MaxInt64
	}
	quotient, remainder := bits.Div64(hi, lo, million)
	if remainder > 0 {
		quotient++
	}
	if quotient > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(quotient)
}

// MaxCost is the most a request can cost: no cache discount is assumed unless
// the cached price is, unusually, the higher one.
func (p Price) MaxCost(inputTokens, outputTokens int64) int64 {
	uncached := p.Cost(Usage{InputTokens: inputTokens, OutputTokens: outputTokens})
	cached := p.Cost(Usage{InputTokens: inputTokens, CachedInputTokens: inputTokens, OutputTokens: outputTokens})
	return max(uncached, cached)
}

func (p PostInput) validate() error {
	if p.OrganizationID == "" || p.IdempotencyKey == "" || p.CreatedBy == "" || p.AmountMicros == 0 {
		return ErrInvalid
	}
	switch p.Kind {
	case KindTopup, KindRefund:
		if p.AmountMicros < 0 {
			return ErrInvalid
		}
	case KindAdjustment:
	default:
		return ErrInvalid
	}
	return nil
}

func (e Entry) matches(p PostInput) bool {
	sameRequest := (e.RequestID == nil) == (p.RequestID == nil) && (e.RequestID == nil || *e.RequestID == *p.RequestID)
	return e.Kind == p.Kind && e.AmountMicros == p.AmountMicros && sameRequest
}

func (p Price) validate() error {
	if p.ModelID == "" || p.CreatedBy == "" || p.InputMicrosPerMillion < 0 ||
		p.OutputMicrosPerMillion < 0 || p.CachedInputMicrosPerMillion < 0 {
		return ErrInvalid
	}
	return nil
}

// NewID returns a prefixed 130-bit random identifier.
func NewID(prefix string) string {
	var value [17]byte
	_, _ = rand.Read(value[:]) // crypto/rand.Read never fails on supported platforms
	return prefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(value[:])[:26]
}

func clampLimit(limit int) int {
	if limit <= 0 || limit > 500 {
		return 100
	}
	return limit
}
