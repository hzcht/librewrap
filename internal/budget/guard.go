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
	epsilon     = 1e-9
)

// Options configures a Guard; zero limits disable the corresponding cap.
type Options struct {
	StoragePath  string
	Currency     string
	DailyLimit   float64
	MonthlyLimit float64
}

// Guard tracks reservations and persistent spend for one currency.
// All methods are safe for concurrent use.
type Guard struct {
	mu           sync.Mutex // protects reserved and ledger
	path         string
	currency     string
	dailyLimit   float64
	monthlyLimit float64
	reserved     float64
	ledger       ledger
	now          func() time.Time
}

type ledger struct {
	Currency     string             `json:"currency,omitempty"`
	SpentDaily   map[string]float64 `json:"spent_daily"`
	SpentMonthly map[string]float64 `json:"spent_monthly"`
	UpdatedAt    string             `json:"updated_at,omitempty"`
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
	if err := json.Unmarshal(data, &g.ledger); err != nil {
		return nil, fmt.Errorf("budget: parse ledger %q: %w", opts.StoragePath, err)
	}
	if g.ledger.Currency != "" && opts.Currency != "" && g.ledger.Currency != opts.Currency {
		return nil, fmt.Errorf("budget: ledger currency %q does not match config currency %q", g.ledger.Currency, opts.Currency)
	}
	g.ledger.Currency = opts.Currency
	if g.ledger.SpentDaily == nil {
		g.ledger.SpentDaily = map[string]float64{}
	}
	if g.ledger.SpentMonthly == nil {
		g.ledger.SpentMonthly = map[string]float64{}
	}
	return g, nil
}

func newLedger(currency string) ledger {
	return ledger{
		Currency:     currency,
		SpentDaily:   map[string]float64{},
		SpentMonthly: map[string]float64{},
	}
}

// Reserve holds an upper-bound estimate. It returns false when the estimate
// would exceed the daily or monthly limit (zero means unlimited).
func (g *Guard) Reserve(estimate float64) bool {
	if estimate < 0 {
		estimate = 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	day := g.ledger.SpentDaily[now.Format(dayLayout)]
	month := g.ledger.SpentMonthly[now.Format(monthLayout)]
	if g.dailyLimit > 0 && day+g.reserved+estimate > g.dailyLimit+epsilon {
		return false
	}
	if g.monthlyLimit > 0 && month+g.reserved+estimate > g.monthlyLimit+epsilon {
		return false
	}
	g.reserved += estimate
	return true
}

// Commit releases the reservation and records the actual cost, persisting the
// ledger atomically when the cost is positive.
func (g *Guard) Commit(reserved, actual float64) error {
	if reserved < 0 {
		reserved = 0
	}
	if actual < 0 {
		actual = 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reserved -= reserved
	if g.reserved < epsilon {
		g.reserved = 0
	}
	if actual == 0 {
		return nil
	}
	now := g.now()
	g.ledger.SpentDaily[now.Format(dayLayout)] += actual
	g.ledger.SpentMonthly[now.Format(monthLayout)] += actual
	g.ledger.UpdatedAt = now.UTC().Format(time.RFC3339)
	return g.persistLocked()
}

func (g *Guard) persistLocked() error {
	data, err := json.MarshalIndent(g.ledger, "", "  ")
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
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("budget: write temp ledger: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("budget: replace ledger: %w", err)
	}
	return nil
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
		SpentToday:   g.ledger.SpentDaily[now.Format(dayLayout)],
		SpentMonth:   g.ledger.SpentMonthly[now.Format(monthLayout)],
		Reserved:     g.reserved,
	}
}
