package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestAttachEventsFileTeesJSONLines(t *testing.T) {
	eventsPath := filepath.Join(t.TempDir(), "logs", "events.jsonl")
	var stderr bytes.Buffer
	base := newLogger(config.LoggingConfig{Level: "info", Format: "console"}, &stderr)
	logger, closer, err := attachEventsFile(base, config.LoggingConfig{Level: "info", EventsFile: eventsPath})
	if err != nil {
		t.Fatalf("attachEventsFile: %v", err)
	}
	logger.With("op", "test").Info("event written", "count", 2)
	if err := closer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	data, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"msg":"event written"`) || !strings.Contains(line, `"op":"test"`) || !strings.Contains(line, `"count":2`) {
		t.Fatalf("events jsonl = %q", line)
	}
	if !strings.Contains(stderr.String(), "event written") {
		t.Fatalf("stderr missing event: %q", stderr.String())
	}
	// An empty path leaves the original logger untouched.
	same, noCloser, err := attachEventsFile(base, config.LoggingConfig{})
	if err != nil || same != base || noCloser != nil {
		t.Fatalf("empty events path changed logger: same=%v closer=%v err=%v", same == base, noCloser, err)
	}
}
