package proxy

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/hzcht/librewrap/internal/budget"
)

// budgetStatusUsage returns the tightest used fraction (spend+reserved over the
// daily/monthly caps), remaining amount, and whether any finite cap exists.
func budgetStatusUsage(st budget.Status) (ratio, remaining float64, limited bool) {
	ratio = -1
	remaining = 0
	check := func(limit, spent float64) {
		if limit <= 0 {
			return
		}
		used := spent + st.Reserved
		r := used / limit
		if !limited || r > ratio {
			ratio = r
		}
		rem := limit - used
		if !limited || rem < remaining {
			remaining = rem
		}
		limited = true
	}
	check(st.DailyLimit, st.SpentToday)
	check(st.MonthlyLimit, st.SpentMonth)
	if !limited {
		return 0, 0, false
	}
	if ratio < 0 {
		ratio = 0
	}
	if remaining < 0 {
		remaining = 0
	}
	return ratio, remaining, true
}

func budgetHeaderName(name string) string {
	if name == "" {
		return "global"
	}
	clean := strings.Map(func(r rune) rune {
		if r >= 32 && r < 127 {
			return r
		}
		return '_'
	}, name)
	if clean == "" {
		return "budget"
	}
	return clean
}

// setBudgetWarningHeader attaches a soft warning when spend+reserved reaches
// the configured warn_at fraction. It never denies a request.
func (s *Server) setBudgetWarningHeader(w http.ResponseWriter, budgetName string) {
	warnAt := s.currentCfg().BudgetGuard.WarnRatio()
	if warnAt <= 0 || s.guard == nil {
		return
	}
	var st budget.Status
	if budgetName != "" {
		got, ok := s.guard.NamedStatus(budgetName)
		if !ok {
			return
		}
		st = got
	} else {
		st = s.guard.Status()
	}
	ratio, remaining, limited := budgetStatusUsage(st)
	if !limited || ratio < warnAt {
		return
	}
	w.Header().Set("X-Librewrap-Budget-Warning", fmt.Sprintf("%s: %.0f%% used, %.2f %s remaining",
		budgetHeaderName(budgetName), ratio*100, remaining, st.Currency))
}

// setBudgetOverflowWarning marks a request allowed past a named budget cap by
// on_cap: warn. It never denies a request.
func (s *Server) setBudgetOverflowWarning(w http.ResponseWriter, budgetName string) {
	name := budgetHeaderName(budgetName)
	w.Header().Set("X-Warning", fmt.Sprintf("budget %q cap reached; request allowed by on_cap=warn", name))
	if w.Header().Get("X-Librewrap-Budget-Warning") == "" {
		w.Header().Set("X-Librewrap-Budget-Warning", fmt.Sprintf("%s: 100%% used, 0.00 %s remaining",
			name, s.currentCfg().BudgetGuard.Currency))
	}
}
