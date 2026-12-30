package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunDrillExercisesPaidAndLocalTiers(t *testing.T) {
	for _, tier := range []string{"", "all", "cheap", "local"} {
		var out bytes.Buffer
		if err := runDrill(&out, tier); err != nil {
			t.Fatalf("runDrill(%q): %v", tier, err)
		}
		got := out.String()
		if (tier == "" || tier == "all" || tier == "cheap") && !strings.Contains(got, "drill cheap: OK provider=drill-paid") {
			t.Fatalf("tier %q output missing paid drill: %s", tier, got)
		}
		if (tier == "" || tier == "all" || tier == "local") && !strings.Contains(got, "drill local: OK provider=drill-local") {
			t.Fatalf("tier %q output missing local drill: %s", tier, got)
		}
	}
	var out bytes.Buffer
	if err := runDrill(&out, "bogus"); err == nil {
		t.Fatal("invalid drill tier must fail")
	}
}
