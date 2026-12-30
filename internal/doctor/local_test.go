package doctor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestLocalProviderDoctorOmitsEmptyAuthorization(t *testing.T) {
	authHeader := "unset"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	cfg := &config.Config{
		Providers: map[string]*config.Provider{
			"local": {BaseURL: srv.URL + "/v1", Runtime: "ollama", TimeoutSec: 5},
		},
	}
	check := checkProvider(context.Background(), cfg, "local", cfg.Providers["local"])
	if !check.OK || authHeader != "" {
		t.Fatalf("local check ok=%v auth=%q note=%q", check.OK, authHeader, check.Note)
	}
}
