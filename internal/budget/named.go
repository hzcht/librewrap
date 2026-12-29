package budget

import (
	"fmt"
	"math"
	"time"
)

func normalizeBoundary(b string) string {
	if b == "utc" {
		return "utc"
	}
	return "local"
}

func cloneBudgets(in map[string]BudgetConfig) map[string]BudgetConfig {
	out := make(map[string]BudgetConfig, len(in))
	for k, v := range in {
		if v.DayBoundary == "" {
			v.DayBoundary = "local"
		}
		out[k] = v
	}
	return out
}

func (g *Guard) boundaries(now time.Time, b BudgetConfig) (string, string) {
	t := now
	if normalizeBoundary(b.DayBoundary) == "utc" {
		t = now.UTC()
	} else {
		t = now.Local()
	}
	return t.Format(dayLayout), t.Format(monthLayout)
}

func (g *Guard) budgetLedgerLocked(name string) *namedLedger {
	if g.ledger.Budgets == nil {
		g.ledger.Budgets = map[string]*namedLedger{}
	}
	nl := g.ledger.Budgets[name]
	if nl == nil {
		nl = &namedLedger{}
		g.ledger.Budgets[name] = nl
	}
	return nl
}

func rolloverLocked(nl *namedLedger, day, month string) {
	if nl.Day.Key != day {
		nl.Day = dayLedger{Key: day}
	}
	if nl.Month.Key != month {
		nl.Month = monthLedger{Key: month}
	}
}

// SetBudgets replaces the named budget definitions without touching the ledger.
func (g *Guard) SetBudgets(in map[string]BudgetConfig) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.budgets = cloneBudgets(in)
}

// ReserveNamed durably holds an upper-bound estimate in a named budget.
// It is fail-closed: a ledger write failure releases the reservation and denies.
func (g *Guard) ReserveNamed(name, reqID string, estimate float64) (bool, error) {
	if estimate < 0 {
		estimate = 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.budgets[name]
	if !ok {
		return false, fmt.Errorf("budget: unknown named budget %q", name)
	}
	now := g.now()
	day, month := g.boundaries(now, b)
	nl := g.budgetLedgerLocked(name)
	rolloverLocked(nl, day, month)
	reserved := g.reservedBy[name]
	if b.HardStop && b.DailyLimit > 0 && nl.Day.Spent+reserved+estimate > b.DailyLimit+epsilon {
		return false, nil
	}
	if b.HardStop && b.MonthlyLimit > 0 && nl.Month.Spent+reserved+estimate > b.MonthlyLimit+epsilon {
		return false, nil
	}
	if reqID == "" {
		reqID = fmt.Sprintf("r-%d", now.UnixNano())
	}
	if _, exists := g.ledger.Pending[reqID]; exists {
		reqID = reqID + "-" + fmt.Sprintf("%d", now.UnixNano())
	}
	prevReserved := g.reservedBy[name]
	prevEntry := g.ledger.Pending[reqID]
	g.reservedBy[name] = reserved + estimate
	g.ledger.Pending[reqID] = &pendingEntry{Budget: name, Amount: estimate, TS: now.UTC().Format(time.RFC3339Nano)}
	if err := g.persistLocked(); err != nil {
		g.reservedBy[name] = prevReserved
		if prevEntry == nil {
			delete(g.ledger.Pending, reqID)
		} else {
			g.ledger.Pending[reqID] = prevEntry
		}
		return false, err
	}
	return true, nil
}

// CommitNamed replaces a named reservation with its actual cost (or releases it when actual is 0).
func (g *Guard) CommitNamed(name, reqID string, reserved, actual float64) error {
	if reserved < 0 {
		reserved = 0
	}
	if actual < 0 {
		actual = 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.budgets[name]
	if !ok {
		return fmt.Errorf("budget: unknown named budget %q", name)
	}
	now := g.now()
	day, month := g.boundaries(now, b)
	nl := g.budgetLedgerLocked(name)
	rolloverLocked(nl, day, month)
	if p, ok := g.ledger.Pending[reqID]; ok {
		if p.Amount > 0 {
			reserved = p.Amount
		}
		delete(g.ledger.Pending, reqID)
	}
	g.reservedBy[name] -= reserved
	if g.reservedBy[name] < epsilon {
		g.reservedBy[name] = 0
	}
	if actual > 0 {
		nl.Day.Spent += actual
		nl.Month.Spent += actual
		g.ledger.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	g.ledger.Version = 2
	return g.persistLocked()
}

// MarkFirstByte records that a paid stream started delivering bytes so a crash
// reconciliation commits the estimate instead of releasing it.
func (g *Guard) MarkFirstByte(name, reqID string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.ledger.Pending[reqID]
	if p == nil || p.Budget != name || p.FirstByte {
		return nil
	}
	p.FirstByte = true
	return g.persistLocked()
}

func (g *Guard) namedStatusLocked(name string, b BudgetConfig, now time.Time) Status {
	day, month := g.boundaries(now, b)
	nl := g.ledger.Budgets[name]
	st := Status{
		Currency:     g.currency,
		DailyLimit:   b.DailyLimit,
		MonthlyLimit: b.MonthlyLimit,
		Reserved:     g.reservedBy[name],
	}
	if nl != nil {
		if nl.Day.Key == day {
			st.SpentToday = nl.Day.Spent
		}
		if nl.Month.Key == month {
			st.SpentMonth = nl.Month.Spent
		}
	}
	return st
}

// NamedStatus returns current spend, limits and reservations for a named budget.
func (g *Guard) NamedStatus(name string) (Status, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.budgets[name]
	if !ok {
		return Status{}, false
	}
	return g.namedStatusLocked(name, b, g.now()), true
}

// NamedStatuses returns a snapshot of every configured named budget.
func (g *Guard) NamedStatuses() map[string]Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	out := make(map[string]Status, len(g.budgets))
	for name, b := range g.budgets {
		out[name] = g.namedStatusLocked(name, b, now)
	}
	return out
}

// RemainingNamed returns the tightest remaining cap (daily or monthly) and false when unlimited.
func (g *Guard) RemainingNamed(name string) (float64, bool) {
	st, ok := g.NamedStatus(name)
	if !ok {
		return 0, false
	}
	rem := math.Inf(1)
	limited := false
	if st.DailyLimit > 0 {
		limited = true
		rem = math.Min(rem, st.DailyLimit-st.SpentToday-st.Reserved)
	}
	if st.MonthlyLimit > 0 {
		limited = true
		rem = math.Min(rem, st.MonthlyLimit-st.SpentMonth-st.Reserved)
	}
	if !limited {
		return 0, false
	}
	if rem < 0 {
		rem = 0
	}
	return rem, true
}

// reconcilePendingLocked settles durable reservations left by a previous process.
// Reservations whose stream already delivered a first byte commit their estimate;
// the rest are released. All pending entries are removed afterwards.
func (g *Guard) reconcilePendingLocked() error {
	if len(g.ledger.Pending) == 0 {
		return nil
	}
	now := g.now()
	changed := false
	for id, p := range g.ledger.Pending {
		if p == nil {
			delete(g.ledger.Pending, id)
			changed = true
			continue
		}
		b, ok := g.budgets[p.Budget]
		if ok && p.FirstByte && p.Amount > 0 {
			day, month := g.boundaries(now, b)
			nl := g.budgetLedgerLocked(p.Budget)
			rolloverLocked(nl, day, month)
			nl.Day.Spent += p.Amount
			nl.Month.Spent += p.Amount
			g.ledger.UpdatedAt = now.UTC().Format(time.RFC3339)
		}
		delete(g.ledger.Pending, id)
		changed = true
	}
	g.reservedBy = map[string]float64{}
	if !changed {
		return nil
	}
	g.ledger.Version = 2
	return g.persistLocked()
}
