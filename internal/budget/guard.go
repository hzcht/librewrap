package budget

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	dayLayout   = "2006-01-02"
	monthLayout = "2006-01"
)

// Options configures a Guard; zero limits disable the corresponding cap.
type Options struct {
	StoragePath  string
	Currency     string
	DailyLimit   float64
	MonthlyLimit float64
	DayBoundary  string
	Budgets      map[string]BudgetConfig
}

// BudgetConfig describes one named budget with its own caps and day boundary.
type BudgetConfig struct {
	DailyLimit   float64
	MonthlyLimit float64
	DayBoundary  string
	HardStop     bool
}

// Guard tracks reservations and persistent spend for one currency.
// All methods are safe for concurrent use.
type Guard struct {
	mu           sync.Mutex // protects reserved, ledger and named state
	path         string
	currency     string
	dailyLimit   float64
	monthlyLimit float64
	reserved     int64
	dayBoundary  string
	budgets      map[string]BudgetConfig
	reservedBy   map[string]int64
	ledger       ledger
	now          func() time.Time
}

type ledger struct {
	Version      int                      `json:"version,omitempty"`
	Currency     string                   `json:"currency,omitempty"`
	SpentDaily   map[string]int64         `json:"spent_daily_units,omitempty"`
	SpentMonthly map[string]int64         `json:"spent_monthly_units,omitempty"`
	Budgets      map[string]*namedLedger  `json:"budgets,omitempty"`
	Pending      map[string]*pendingEntry `json:"pending,omitempty"`
	UpdatedAt    string                   `json:"updated_at,omitempty"`
}

type namedLedger struct {
	Day      dayLedger   `json:"day"`
	Month    monthLedger `json:"month"`
	Reserved int64       `json:"reserved_units,omitempty"`
}

type dayLedger struct {
	Key   string `json:"key"`
	Spent int64  `json:"spent_units"`
}

type monthLedger struct {
	Key   string `json:"key"`
	Spent int64  `json:"spent_units"`
}

type pendingEntry struct {
	Budget    string `json:"budget"`
	Amount    int64  `json:"amount_units"`
	TS        string `json:"ts"`
	FirstByte bool   `json:"first_byte"`
}

// Status is a point-in-time snapshot of the guard state for CLI reporting.
type Status struct {
	Currency     string  `json:"currency"`
	DailyLimit   float64 `json:"daily_limit"`
	MonthlyLimit float64 `json:"monthly_limit"`
	SpentToday   float64 `json:"spent_today"`
	SpentMonth   float64 `json:"spent_month"`
	Reserved     float64 `json:"reserved"`
}

// New loads or creates the ledger at opts.StoragePath.
// It errors on corrupt JSON, unreadable files or a currency mismatch.
func New(opts Options) (*Guard, error) {
	if opts.StoragePath == "" {
		return nil, errors.New("budget: storage path is empty")
	}
	g := &Guard{
		path:         opts.StoragePath,
		currency:     opts.Currency,
		dailyLimit:   opts.DailyLimit,
		monthlyLimit: opts.MonthlyLimit,
		dayBoundary:  normalizeBoundary(opts.DayBoundary),
		budgets:      cloneBudgets(opts.Budgets),
		reservedBy:   map[string]int64{},
		now:          time.Now,
		ledger:       newLedger(opts.Currency),
	}
	data, err := os.ReadFile(opts.StoragePath)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return nil, fmt.Errorf("budget: read ledger %q: %w", opts.StoragePath, err)
	}
	if len(data) == 0 {
		return g, nil
	}
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("budget: parse ledger %q: %w", opts.StoragePath, err)
	}
	migrated := probe.Version < ledgerVersion
	if migrated {
		var old ledgerV2
		if err := json.Unmarshal(data, &old); err != nil {
			return nil, fmt.Errorf("budget: parse ledger %q: %w", opts.StoragePath, err)
		}
		g.ledger = old.convert()
	} else if err := json.Unmarshal(data, &g.ledger); err != nil {
		return nil, fmt.Errorf("budget: parse ledger %q: %w", opts.StoragePath, err)
	}
	if g.ledger.Currency != "" && opts.Currency != "" && g.ledger.Currency != opts.Currency {
		return nil, fmt.Errorf("budget: ledger currency %q does not match config currency %q", g.ledger.Currency, opts.Currency)
	}
	g.ledger.Currency = opts.Currency
	if g.ledger.SpentDaily == nil {
		g.ledger.SpentDaily = map[string]int64{}
	}
	if g.ledger.SpentMonthly == nil {
		g.ledger.SpentMonthly = map[string]int64{}
	}
	if g.ledger.Budgets == nil {
		g.ledger.Budgets = map[string]*namedLedger{}
	}
	if g.ledger.Pending == nil {
		g.ledger.Pending = map[string]*pendingEntry{}
	}
	if err := g.reconcilePendingLocked(); err != nil {
		return nil, err
	}
	if migrated {
		if err := g.persistLocked(); err != nil {
			return nil, err
		}
	}
	return g, nil
}

func newLedger(currency string) ledger {
	return ledger{
		Currency:     currency,
		SpentDaily:   map[string]int64{},
		SpentMonthly: map[string]int64{},
		Budgets:      map[string]*namedLedger{},
		Pending:      map[string]*pendingEntry{},
	}
}

// Reserve holds an upper-bound estimate. It returns false when the estimate
// would exceed the daily or monthly limit (zero means unlimited).
func (g *Guard) Reserve(estimate float64) bool {
	estimateUnits := toUnits(estimate)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	day := g.ledger.SpentDaily[now.Format(dayLayout)]
	month := g.ledger.SpentMonthly[now.Format(monthLayout)]
	if g.dailyLimit > 0 && day+g.reserved+estimateUnits > toUnits(g.dailyLimit) {
		return false
	}
	if g.monthlyLimit > 0 && month+g.reserved+estimateUnits > toUnits(g.monthlyLimit) {
		return false
	}
	g.reserved += estimateUnits
	return true
}

// Commit releases the reservation and records the actual cost, persisting the
// ledger atomically when the cost is positive.
func (g *Guard) Commit(reserved, actual float64) error {
	reservedUnits := toUnits(reserved)
	actualUnits := toUnits(actual)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserved -= reservedUnits
	if g.reserved < 0 {
		g.reserved = 0
	}
	if actualUnits == 0 {
		return nil
	}
	now := g.now()
	g.ledger.SpentDaily[now.Format(dayLayout)] += actualUnits
	g.ledger.SpentMonthly[now.Format(monthLayout)] += actualUnits
	g.ledger.UpdatedAt = now.UTC().Format(time.RFC3339)
	return g.persistLocked()
}

func (g *Guard) persistLocked() error {
	g.ledger.Version = ledgerVersion
	data, err := json.Marshal(g.ledger)
	if err != nil {
		return fmt.Errorf("budget: encode ledger: %w", err)
	}
	dir := filepath.Dir(g.path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("budget: create ledger dir: %w", err)
		}
	}
	return replaceFileAtomic(g.path, append(data, '\n'))
}

func replaceFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	// #nosec G304 -- ledger path is operator-configured; tmp is derived from it.
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("budget: write temp ledger: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("budget: write temp ledger: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("budget: sync temp ledger: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("budget: close temp ledger: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("budget: replace ledger: %w", err)
	}
	return nil
}

// SetDayBoundary replaces the default day boundary ("local" or "utc").
func (g *Guard) SetDayBoundary(b string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dayBoundary = normalizeBoundary(b)
}

// UpdateLimits replaces the daily and monthly caps without touching the ledger.
// Callers must validate that limits are non-negative numbers.
func (g *Guard) UpdateLimits(daily, monthly float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dailyLimit = daily
	g.monthlyLimit = monthly
}

// Status returns current spend, reservations and configured limits.
func (g *Guard) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	return Status{
		Currency:     g.currency,
		DailyLimit:   g.dailyLimit,
		MonthlyLimit: g.monthlyLimit,
		SpentToday:   fromUnits(g.ledger.SpentDaily[now.Format(dayLayout)]),
		SpentMonth:   fromUnits(g.ledger.SpentMonthly[now.Format(monthLayout)]),
		Reserved:     fromUnits(g.reserved),
	}
}
