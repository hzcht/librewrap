package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/proxy"
)

func TestWatchConfigSkipsNoOpSaveWithDebounce(t *testing.T) {
	t.Setenv("CMD_RUNTIME_KEY", "rt-key")
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "librewrap.pid")
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, runtimeYAML("127.0.0.1:18099", pidPath))
	envPath := filepath.Join(dir, ".env")
	writeFile(t, envPath, "CMD_RUNTIME_KEY=from-file\n")
	cfg, err := loadConfigFresh(cfgPath, envPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath: cfg.BudgetGuard.StoragePath, Currency: cfg.BudgetGuard.Currency,
	})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf lockedBuffer
	logger := newLogger(cfg.Logging, &logBuf)
	srv := proxy.New(cfg, guard, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchConfigInterval(ctx, cfgPath, envPath, srv, logger, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // let the watcher capture its baseline signature

	// Touch the same content: debounce coalesces the metadata change and
	// Reload skips the semantically identical config.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(cfgPath, future, future); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		return strings.Contains(logBuf.String(), "config reload skipped")
	})
	if strings.Contains(logBuf.String(), "config reloaded") {
		t.Fatalf("no-op save must not log config reloaded:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), `"op":"reload"`) {
		t.Fatalf("no-op log missing op attribute: %s", logBuf.String())
	}
	cancel()
}
