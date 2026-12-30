package doctor

import (
	"reflect"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestColdReservesListsUnusedPoolCandidates(t *testing.T) {
	cfg := &config.Config{
		Aliases: map[string]*config.Alias{
			"a/free": {
				Type: "pool",
				Pool: []config.PoolEntry{
					{Provider: "warm", Model: "m1"},
					{Provider: "cold", Model: "m2"},
					{Provider: "failed", Model: "m3"},
				},
			},
			"a/direct": {Type: "direct", Provider: "cold", Model: "m2"},
		},
	}
	providers := map[string]struct {
		Requests int64 `json:"requests"`
		Errors   int64 `json:"errors"`
	}{
		"warm":   {Requests: 10},
		"cold":   {},
		"failed": {Errors: 3},
	}
	got := coldReserves(cfg, providers)
	want := []string{"cold/m2 in alias a/free"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("coldReserves = %v, want %v", got, want)
	}
	if got := coldReserves(nil, providers); got != nil {
		t.Fatalf("nil cfg coldReserves = %v", got)
	}
}
