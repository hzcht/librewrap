package doctor

import (
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestLocalTierWarnings(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]*config.Provider{
			"ollama": {Runtime: "ollama"},
		},
	}
	got := strings.Join(localTierWarnings(cfg), "\n")
	if !strings.Contains(got, "local tier configured but not referenced") || !strings.Contains(got, "ollama (ollama)") {
		t.Fatalf("unused local warning = %q", got)
	}
	cfg.Aliases = map[string]*config.Alias{
		"librewrap/local": {Type: "pool", Pool: []config.PoolEntry{{Provider: "ollama", Model: "qwen"}}},
	}
	got = strings.Join(localTierWarnings(cfg), "\n")
	if !strings.Contains(got, "local tier available") || !strings.Contains(got, "drill --tier local") {
		t.Fatalf("used local warning = %q", got)
	}
	if got := localTierWarnings(&config.Config{}); len(got) != 0 {
		t.Fatalf("no local provider warning = %v", got)
	}
}
