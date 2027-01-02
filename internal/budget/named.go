package budget

import (
	"fmt"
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
	estimateUnits := toUnits(estimate)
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
	if b.HardStop && b.DailyLimit > 0 && nl.Day.Spent+reserved+estimateUnits > toUnits(b.DailyLimit) {
		return false, nil
	}
	if b.HardStop && b.MonthlyLimit > 0 && nl.Month.Spent+reserved+estimateUnits > toUnits(b.MonthlyLimit) {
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
	g.reservedBy[name] = reserved + estimateUnits
	g.ledger.Pending[reqID] = &pendingEntry{Budget: name, Amount: estimateUnits, TS: now.UTC().Format(time.RFC3339Nano)}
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
	reservedUnits := toUnits(reserved)
	actualUnits := toUnits(actual)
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
			reservedUnits = p.Amount
		}
		delete(g.ledger.Pending, reqID)
	}
	g.reservedBy[name] -= reservedUnits
	if g.reservedBy[name] < 0 {
		g.reservedBy[name] = 0
	}
	if actualUnits > 0 {
		nl.Day.Spent += actualUnits
		nl.Month.Spent += actualUnits
		g.ledger.UpdatedAt = now.UTC().Format(time.RFC3339)
	}
	return g.persistLocked()
}

// Reconcile rebuilds in-memory reservations from durable pending entries and
// returns the number of budget reservation values that had drifted. The durable
// pending map is the source of truth; active reservations are never released.
func (g *Guard) Reconcile() (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	want := make(map[string]int64)
	for _, p := range g.ledger.Pending {
		if p != nil && p.Budget != "" {
			want[p.Budget] += p.Amount
		}
	}
	drift := 0
	for name, amount := range want {
		if g.reservedBy[name] != amount {
			g.reservedBy[name] = amount
			drift++
		}
	}
	for name, amount := range g.reservedBy {
		if _, ok := want[name]; !ok && amount != 0 {
			g.reservedBy[name] = 0
			drift++
		}
	}
	return drift, nil
}

// ResetAfterNamed returns the time until the next rollover that restores
// headroom for the named budget. It uses the binding cap: a monthly cap reached
// by spend or by the pending estimate yields the month boundary, otherwise the
// day boundary. It never mutates state.
func (g *Guard) ResetAfterNamed(name string, estimate float64) (time.Duration, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.budgets[name]
	if !ok {
		return 0, false
	}
	now := g.now()
	day, month := g.boundaries(now, b)
	var daySpent, monthSpent int64
	if nl := g.ledger.Budgets[name]; nl != nil {
		if nl.Day.Key == day {
			daySpent = nl.Day.Spent
		}
		if nl.Month.Key == month {
			monthSpent = nl.Month.Spent
		}
	}
	reserved := g.reservedBy[name]
	est := toUnits(estimate)
	monthHit := b.MonthlyLimit > 0 && monthSpent+reserved+est > toUnits(b.MonthlyLimit)
	dayHit := b.DailyLimit > 0 && daySpent+reserved+est > toUnits(b.DailyLimit)
	loc := now.Local()
	if normalizeBoundary(b.DayBoundary) == "utc" {
		loc = now.UTC()
	}
	nextMonth := func() time.Time {
		return time.Date(loc.Year(), loc.Month()+1, 1, 0, 0, 0, 0, loc.Location())
	}
	nextDay := func() time.Time {
		return time.Date(loc.Year(), loc.Month(), loc.Day()+1, 0, 0, 0, 0, loc.Location())
	}
	switch {
	case monthHit || (b.MonthlyLimit > 0 && b.DailyLimit == 0):
		return nextMonth().Sub(loc), true
	case dayHit || b.DailyLimit > 0:
		return nextDay().Sub(loc), true
	case b.MonthlyLimit > 0:
		return nextMonth().Sub(loc), true
	default:
		return 0, false
	}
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
		Reserved:     fromUnits(g.reservedBy[name]),
	}
	if nl != nil {
		if nl.Day.Key == day {
			st.SpentToday = fromUnits(nl.Day.Spent)
		}
		if nl.Month.Key == month {
			st.SpentMonth = fromUnits(nl.Month.Spent)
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
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.budgets[name]
	if !ok {
		return 0, false
	}
	now := g.now()
	day, month := g.boundaries(now, b)
	nl := g.ledger.Budgets[name]
	var daySpent, monthSpent int64
	if nl != nil {
		if nl.Day.Key == day {
			daySpent = nl.Day.Spent
		}
		if nl.Month.Key == month {
			monthSpent = nl.Month.Spent
		}
	}
	var rem int64
	limited := false
	check := func(limit float64, spent int64) {
		if limit <= 0 {
			return
		}
		r := toUnits(limit) - spent - g.reservedBy[name]
		if !limited || r < rem {
			rem = r
		}
		limited = true
	}
	check(b.DailyLimit, daySpent)
	check(b.MonthlyLimit, monthSpent)
	if !limited {
		return 0, false
	}
	if rem < 0 {
		rem = 0
	}
	return fromUnits(rem), true
}

// reconcilePendingLocked settles durable reservations left by a previous process.
// Reservations whose stream already delivered a first byte commit their estimate;
// the rest are released. All pending entries are removed afterwards.
func (g *Guard) reconcilePendingLocked() error {
	if len(g.ledger.Pending) == 0 {
		return nil
	}
	now := g.now()
	for id, p := range g.ledger.Pending {
		if p == nil {
			delete(g.ledger.Pending, id)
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
	}
	g.reservedBy = map[string]int64{}
	return g.persistLocked()
}
