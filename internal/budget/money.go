package budget

import "math"

const (
	ledgerVersion = 3
	// moneyScale stores currency amounts as integer units of 1/10000.
	moneyScale = 10000
)

// toUnits converts a currency amount to integer 1/10000 units.
// Negative, NaN and infinite values are treated as zero.
func toUnits(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return int64(math.Round(v * moneyScale))
}

// fromUnits converts integer 1/10000 units back to a currency amount.
func fromUnits(u int64) float64 {
	if u == 0 {
		return 0
	}
	return float64(u) / moneyScale
}

// ledgerV2 is the float64 ledger schema written by librewrap <= 0.9.x.
// It exists only to migrate existing ledgers to the integer-unit v3 schema.
type ledgerV2 struct {
	Version      int                        `json:"version,omitempty"`
	Currency     string                     `json:"currency,omitempty"`
	SpentDaily   map[string]float64         `json:"spent_daily,omitempty"`
	SpentMonthly map[string]float64         `json:"spent_monthly,omitempty"`
	Budgets      map[string]*namedLedgerV2  `json:"budgets,omitempty"`
	Pending      map[string]*pendingEntryV2 `json:"pending,omitempty"`
	UpdatedAt    string                     `json:"updated_at,omitempty"`
}

type namedLedgerV2 struct {
	Day      dayLedgerV2   `json:"day"`
	Month    monthLedgerV2 `json:"month"`
	Reserved float64       `json:"reserved,omitempty"`
}

type dayLedgerV2 struct {
	Key   string  `json:"key"`
	Spent float64 `json:"spent"`
}

type monthLedgerV2 struct {
	Key   string  `json:"key"`
	Spent float64 `json:"spent"`
}

type pendingEntryV2 struct {
	Budget    string  `json:"budget"`
	Amount    float64 `json:"amount"`
	TS        string  `json:"ts"`
	FirstByte bool    `json:"first_byte"`
}

func (old *ledgerV2) convert() ledger {
	out := ledger{
		Currency:     old.Currency,
		SpentDaily:   make(map[string]int64, len(old.SpentDaily)),
		SpentMonthly: make(map[string]int64, len(old.SpentMonthly)),
		Budgets:      make(map[string]*namedLedger, len(old.Budgets)),
		Pending:      make(map[string]*pendingEntry, len(old.Pending)),
		UpdatedAt:    old.UpdatedAt,
	}
	for day, spent := range old.SpentDaily {
		out.SpentDaily[day] = toUnits(spent)
	}
	for month, spent := range old.SpentMonthly {
		out.SpentMonthly[month] = toUnits(spent)
	}
	for name, nl := range old.Budgets {
		if nl == nil {
			continue
		}
		out.Budgets[name] = &namedLedger{
			Day:      dayLedger{Key: nl.Day.Key, Spent: toUnits(nl.Day.Spent)},
			Month:    monthLedger{Key: nl.Month.Key, Spent: toUnits(nl.Month.Spent)},
			Reserved: toUnits(nl.Reserved),
		}
	}
	for id, p := range old.Pending {
		if p == nil {
			continue
		}
		out.Pending[id] = &pendingEntry{
			Budget:    p.Budget,
			Amount:    toUnits(p.Amount),
			TS:        p.TS,
			FirstByte: p.FirstByte,
		}
	}
	return out
}
