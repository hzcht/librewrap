package doctor

import (
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
)

func TestDoctorBudgetWarningThresholds(t *testing.T) {
	var warnings []string
	appendBudgetWarning(&warnings, "global", budget.Status{Currency: "RUB", DailyLimit: 100, SpentToday: 69, Reserved: 10}, 0.8)
	if len(warnings) != 0 {
		t.Fatalf("below threshold warning = %v", warnings)
	}
	appendBudgetWarning(&warnings, "cheap", budget.Status{Currency: "RUB", DailyLimit: 10, SpentToday: 8, Reserved: 1}, 0.8)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "budget warning: cheap at 90.0%") || !strings.Contains(warnings[0], "warn_at=0.80") {
		t.Fatalf("budget warnings = %v", warnings)
	}
	appendBudgetWarning(&warnings, "monthly", budget.Status{Currency: "RUB", MonthlyLimit: 100, SpentMonth: 85}, 0.8)
	if len(warnings) != 2 || !strings.Contains(warnings[1], "monthly at 85.0%") {
		t.Fatalf("monthly warnings = %v", warnings)
	}
	appendBudgetWarning(&warnings, "unlimited", budget.Status{Currency: "RUB"}, 0.8)
	if len(warnings) != 2 {
		t.Fatalf("unlimited budget produced warning: %v", warnings)
	}
}
