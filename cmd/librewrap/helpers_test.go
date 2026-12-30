package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/envfile"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		os.Exit(helperServe())
	}
	os.Exit(m.Run())
}

func helperServe() int {
	var cfgPath, envPath, pidPath string
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			if i+1 < len(args) {
				cfgPath = args[i+1]
				i++
			}
		case "--env-file":
			if i+1 < len(args) {
				envPath = args[i+1]
				i++
			}
		case "--pid-file":
			if i+1 < len(args) {
				pidPath = args[i+1]
				i++
			}
		}
	}
	if envPath != "" {
		if err := envfile.Load(envPath); err != nil {
			return 2
		}
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return 2
	}
	if pidPath != "" {
		if err := writePIDFile(pidPath, os.Getpid()); err != nil {
			return 2
		}
	}
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return 2
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"librewrap","version":"helper","started_at":"2026-01-01T00:00:00Z"}`))
	})
	mux.HandleFunc("/admin/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"shutting_down"}`))
		go func() {
			time.Sleep(20 * time.Millisecond)
			os.Exit(0)
		}()
	})
	if err := http.Serve(ln, mux); err != nil { // #nosec G114 -- test helper server without timeouts
		return 2
	}
	return 0
}

func TestHelperSleeper(t *testing.T) {
	if os.Getenv("GO_WANT_SLEEPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// lockedBuffer is a concurrency-safe log sink for tests whose logs are read
// while a watcher or server goroutine is still writing.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
