package ledger

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Memory implements Store in one process. It backs unit tests and the edge's
// demo mode; it loses everything on restart and must never hold real money.
type Memory struct {
	mu       sync.Mutex
	now      func() time.Time
	callers  map[[32]byte]Caller
	models   map[string]Model
	accounts map[string]*Account
	prices   []Price
	entries  []Entry
	requests map[string]*memoryRequest
	order    []string
}

type memoryRequest struct {
	Request
	price     Price
	expiresAt time.Time
}

var _ Store = (*Memory)(nil)

func NewMemory() *Memory {
	return &Memory{now: time.Now, callers: map[[32]byte]Caller{}, models: map[string]Model{},
		accounts: map[string]*Account{}, requests: map[string]*memoryRequest{}}
}

func (m *Memory) AddCaller(digest [32]byte, caller Caller) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callers[digest] = caller
}

func (m *Memory) AddModel(model Model) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.models[model.ID] = model
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Authenticate(_ context.Context, digest [32]byte) (Caller, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	caller, ok := m.callers[digest]
	if !ok {
		return Caller{}, ErrNotFound
	}
	return caller, nil
}

func (m *Memory) Models(_ context.Context, ids []string) ([]Model, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var models []Model
	for _, id := range ids {
		if model, ok := m.models[id]; ok {
			models = append(models, model)
		}
	}
	return models, nil
}

func (m *Memory) Reserve(_ context.Context, input ReserveInput) (Reservation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.accounts[input.Caller.OrganizationID]
	if !ok {
		return Reservation{}, ErrNoAccount
	}
	now := m.now()
	var requests, tokens int64
	for _, request := range m.requests {
		if request.APIKeyID == input.Caller.APIKeyID && request.CreatedAt.After(now.Add(-time.Minute)) {
			requests++
			tokens += request.InputTokens + request.OutputTokens
		}
	}
	if requests >= input.Caller.RPM || tokens >= input.Caller.TPM {
		return Reservation{}, ErrRateLimited
	}
	price, ok := m.price(input.ModelID, input.Caller.OrganizationID, account.Currency, now)
	if !ok {
		return Reservation{}, ErrNoPrice
	}
	hold := price.MaxCost(input.MaxInputTokens, input.MaxOutputTokens)
	available := account.BalanceMicros - account.HeldMicros
	if available <= 0 || hold > available {
		return Reservation{}, ErrInsufficientBalance
	}
	account.HeldMicros += hold
	m.requests[input.RequestID] = &memoryRequest{price: price, expiresAt: now.Add(input.TTL), Request: Request{
		ID: input.RequestID, OrganizationID: input.Caller.OrganizationID, APIKeyID: input.Caller.APIKeyID,
		ModelID: input.ModelID, PriceID: price.ID, Stream: input.Stream, Status: StatusReserved, HoldMicros: hold, CreatedAt: now}}
	m.order = append(m.order, input.RequestID)
	return Reservation{RequestID: input.RequestID, Price: price, HoldMicros: hold}, nil
}

func (m *Memory) price(model, organization, currency string, now time.Time) (Price, bool) {
	var best Price
	found := false
	for _, price := range m.prices { // later prices win ties
		if price.ModelID != model || price.Currency != currency || price.EffectiveFrom.After(now) ||
			(price.OrganizationID != nil && *price.OrganizationID != organization) {
			continue
		}
		contract, bestContract := price.OrganizationID != nil, best.OrganizationID != nil
		if !found || (contract && !bestContract) || (contract == bestContract && !price.EffectiveFrom.Before(best.EffectiveFrom)) {
			best, found = price, true
		}
	}
	return best, found
}

func (m *Memory) Settle(_ context.Context, id string, usage Usage, timing Timing, actor string) (Request, error) {
	if !usage.Valid() {
		return Request{}, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	request, ok := m.requests[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	if request.Status == StatusSettled && request.Usage == usage {
		return request.Request, nil
	}
	if request.Status != StatusReserved && request.Status != StatusNeedsReview {
		return Request{}, ErrNotOpen
	}
	account := m.accounts[request.OrganizationID]
	charge := request.price.Cost(usage)
	account.HeldMicros -= request.HoldMicros
	account.BalanceMicros -= charge
	if charge > 0 {
		m.entries = append(m.entries, Entry{ID: NewID("le_"), OrganizationID: request.OrganizationID, Kind: KindCharge,
			AmountMicros: -charge, BalanceAfterMicros: account.BalanceMicros, RequestID: &id,
			IdempotencyKey: "charge:" + id, CreatedBy: actor, CreatedAt: m.now()})
	}
	request.Usage, request.ChargeMicros = usage, charge
	m.finish(request, StatusSettled, request.Reason, timing)
	return request.Request, nil
}

func (m *Memory) Release(_ context.Context, id, reason string, timing Timing) (Request, error) {
	return m.close(id, StatusReleased, reason, timing)
}

func (m *Memory) MarkForReview(_ context.Context, id, reason string, timing Timing) (Request, error) {
	return m.close(id, StatusNeedsReview, reason, timing)
}

func (m *Memory) close(id, status, reason string, timing Timing) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	request, ok := m.requests[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	if request.Status == status {
		return request.Request, nil
	}
	if request.Status != StatusReserved && !(request.Status == StatusNeedsReview && status == StatusReleased) {
		return Request{}, ErrNotOpen
	}
	if status == StatusReleased {
		m.accounts[request.OrganizationID].HeldMicros -= request.HoldMicros
	}
	m.finish(request, status, reason, timing)
	return request.Request, nil
}

func (m *Memory) finish(request *memoryRequest, status, reason string, timing Timing) {
	now := m.now()
	request.Status, request.Reason, request.FinishedAt = status, reason, &now
	if timing.Latency > 0 {
		request.LatencyMS = timing.Latency.Milliseconds()
	}
	if timing.FirstToken > 0 {
		request.FirstTokenMS = timing.FirstToken.Milliseconds()
	}
}

func (m *Memory) ExpireStale(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var count int64
	for _, request := range m.requests {
		if request.Status == StatusReserved && request.expiresAt.Before(m.now()) {
			m.finish(request, StatusNeedsReview, "expired", Timing{})
			count++
		}
	}
	return count, nil
}

func (m *Memory) Post(_ context.Context, input PostInput) (Entry, error) {
	if err := input.validate(); err != nil {
		return Entry{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	account, ok := m.accounts[input.OrganizationID]
	if !ok {
		currency := input.Currency
		if currency == "" {
			currency = "CNY"
		}
		account = &Account{OrganizationID: input.OrganizationID, OrganizationName: input.OrganizationID, Currency: currency}
	} else if input.Currency != "" && input.Currency != account.Currency {
		return Entry{}, ErrInvalid
	}
	var refunded int64
	for _, entry := range m.entries {
		if entry.OrganizationID == input.OrganizationID && entry.IdempotencyKey == input.IdempotencyKey {
			if !entry.matches(input) {
				return Entry{}, ErrIdempotencyConflict
			}
			return entry, nil
		}
		if input.RequestID != nil && entry.Kind == KindRefund && entry.RequestID != nil && *entry.RequestID == *input.RequestID {
			refunded += entry.AmountMicros
		}
	}
	if input.RequestID != nil {
		request, ok := m.requests[*input.RequestID]
		if !ok || request.OrganizationID != input.OrganizationID {
			return Entry{}, ErrNotFound
		}
		if input.Kind == KindRefund && refunded+input.AmountMicros > request.ChargeMicros {
			return Entry{}, ErrInvalid
		}
	}
	m.accounts[input.OrganizationID] = account
	account.BalanceMicros += input.AmountMicros
	entry := Entry{ID: NewID("le_"), OrganizationID: input.OrganizationID, Kind: input.Kind, AmountMicros: input.AmountMicros,
		BalanceAfterMicros: account.BalanceMicros, RequestID: input.RequestID, IdempotencyKey: input.IdempotencyKey,
		Note: input.Note, CreatedBy: input.CreatedBy, CreatedAt: m.now()}
	m.entries = append(m.entries, entry)
	return entry, nil
}

func (m *Memory) SetPrice(_ context.Context, price Price) (Price, error) {
	if err := price.validate(); err != nil {
		return Price{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	price.ID = NewID("price_")
	if price.Currency == "" {
		price.Currency = "CNY"
	}
	if price.EffectiveFrom.IsZero() {
		price.EffectiveFrom = m.now()
	}
	m.prices = append(m.prices, price)
	return price, nil
}

func (m *Memory) Accounts(context.Context) ([]Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	accounts := []Account{}
	for _, account := range m.accounts {
		snapshot := *account
		snapshot.AvailableMicros = snapshot.BalanceMicros - snapshot.HeldMicros
		accounts = append(accounts, snapshot)
	}
	return accounts, nil
}

func (m *Memory) Entries(_ context.Context, organization string, limit int) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries := []Entry{}
	for _, entry := range slices.Backward(m.entries) {
		if (organization == "" || entry.OrganizationID == organization) && len(entries) < clampLimit(limit) {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func (m *Memory) Requests(_ context.Context, organization, status string, limit int) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	requests := []Request{}
	for _, id := range slices.Backward(m.order) {
		request := m.requests[id].Request
		if (organization == "" || request.OrganizationID == organization) && (status == "" || request.Status == status) && len(requests) < clampLimit(limit) {
			requests = append(requests, request)
		}
	}
	return requests, nil
}

func (m *Memory) Prices(context.Context) ([]Price, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Price{}, m.prices...), nil
}
