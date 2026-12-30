package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/hzcht/librewrap/internal/config"
)

// attachEventsFile tees structured events to an append-only JSONL file. The
// same records already emitted to stderr are written; no request bodies, keys
// or secrets are added here.
func attachEventsFile(logger *slog.Logger, cfg config.LoggingConfig) (*slog.Logger, io.Closer, error) {
	path := cfg.EventsFile
	if path == "" {
		return logger, nil, nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, nil, fmt.Errorf("mkdir events_file dir: %w", err)
		}
	}
	// #nosec G304 -- events_file is an operator-configured local path.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open events_file: %w", err)
	}
	fileLogger := newLogger(config.LoggingConfig{Level: cfg.Level, Format: "json"}, f)
	return slog.New(multiHandler{handlers: []slog.Handler{logger.Handler(), fileLogger.Handler()}}), f, nil
}

type multiHandler struct {
	handlers []slog.Handler
}

func (m multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (m multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var firstErr error
	for _, h := range m.handlers {
		if !h.Enabled(ctx, r.Level) {
			continue
		}
		if err := h.Handle(ctx, r.Clone()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		out[i] = h.WithAttrs(attrs)
	}
	return multiHandler{handlers: out}
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	out := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		out[i] = h.WithGroup(name)
	}
	return multiHandler{handlers: out}
}
