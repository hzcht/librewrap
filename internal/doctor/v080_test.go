package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV080OpencodeDefaultModelBypassWarning(t *testing.T) {
	cfg := opencodeTestConfig(t, 32000, 8192)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	base := `"providers":{"librewrap":{"settings":{"baseURL":"http://127.0.0.1:18080/v1"},"models":{"free":{"modelID":"librewrap/free","limit":{"context":256000,"output":65536}}}}}`
	bypass := write("bypass.json", `{"model":"redmadrouter/deepseek-v4-flash",`+base+`}`)
	warnings := strings.Join(checkOpencode(cfg, bypass), "\n")
	if !strings.Contains(warnings, "opencode_default_model_bypass") || !strings.Contains(warnings, "redmadrouter/deepseek-v4-flash") {
		t.Fatalf("bypass warnings = %q", warnings)
	}
	served := write("served.json", `{"model":"librewrap/free",`+base+`}`)
	if got := checkOpencode(cfg, served); len(got) != 0 {
		t.Fatalf("served default model produced warnings: %v", got)
	}
}
