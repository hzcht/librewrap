package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const stateSchemaVersion = 1

type persistedQuotaState struct {
	MinuteStart time.Time `json:"minute_start"`
	MinuteCount int       `json:"minute_count"`
	DayStart    time.Time `json:"day_start"`
	DayCount    int       `json:"day_count"`
}

type persistedCooldown struct {
	Provider   string    `json:"provider"`
	Model      string    `json:"model"`
	Failures   int       `json:"failures"`
	Until      time.Time `json:"until"`
	LastStatus int       `json:"last_status"`
	Reason     string    `json:"reason,omitempty"`
}

type persistedProviderCooldown struct {
	Provider   string    `json:"provider"`
	Failures   int       `json:"failures"`
	Until      time.Time `json:"until"`
	LastStatus int       `json:"last_status"`
	Reason     string    `json:"reason,omitempty"`
}

// persistedKeyCooldown stores only the provider and key index, never the key
// value or its hash.
type persistedKeyCooldown struct {
	Provider string    `json:"provider"`
	Index    int       `json:"index"`
	Until    time.Time `json:"until"`
}

// persistedState is the non-secret operational snapshot saved to
// server.state_file. It never contains API keys, request bodies, prompts or
// sticky lineage hashes.
type persistedState struct {
	Version           int                               `json:"version"`
	SavedAt           string                            `json:"saved_at"`
	LoadDay           string                            `json:"load_day,omitempty"`
	ProviderLoad      map[string]int64                  `json:"provider_load,omitempty"`
	ModelLoad         map[string]map[string]int64       `json:"model_load,omitempty"`
	ProviderQuota     map[string]persistedQuotaState    `json:"provider_quota,omitempty"`
	Cooldowns         []persistedCooldown               `json:"cooldowns,omitempty"`
	ProviderCooldowns []persistedProviderCooldown       `json:"provider_cooldowns,omitempty"`
	KeyCooldowns      []persistedKeyCooldown            `json:"key_cooldowns,omitempty"`
	StreamBreaks      map[string]map[string][]time.Time `json:"stream_breaks,omitempty"`
}

func (s *Server) markStateDirty() {
	s.stateDirty.Store(true)
}

func (s *Server) snapshotState(now time.Time) persistedState {
	now = now.UTC()
	out := persistedState{
		Version:       stateSchemaVersion,
		SavedAt:       now.Format(time.RFC3339),
		LoadDay:       now.Format("2006-01-02"),
		ProviderLoad:  map[string]int64{},
		ModelLoad:     map[string]map[string]int64{},
		ProviderQuota: map[string]persistedQuotaState{},
	}

	s.quotaMu.Lock()
	if s.loadDay == out.LoadDay {
		for name, count := range s.providerLoad {
			if count > 0 {
				out.ProviderLoad[name] = count
			}
		}
		for key, count := range s.modelLoad {
			if count <= 0 {
				continue
			}
			provider, model, ok := strings.Cut(key, "\x00")
			if !ok {
				continue
			}
			if out.ModelLoad[provider] == nil {
				out.ModelLoad[provider] = map[string]int64{}
			}
			out.ModelLoad[provider][model] = count
		}
	}
	minStart := now.Truncate(time.Minute)
	dayStart := now.Truncate(24 * time.Hour)
	for name, st := range s.quotaStates {
		if st == nil {
			continue
		}
		q := persistedQuotaState{
			MinuteStart: minStart, MinuteCount: st.minuteCount,
			DayStart: dayStart, DayCount: st.dayCount,
		}
		if !st.minuteStart.Equal(minStart) {
			q.MinuteCount = 0
		}
		if !st.dayStart.Equal(dayStart) {
			q.DayCount = 0
		}
		if q.MinuteCount > 0 || q.DayCount > 0 {
			out.ProviderQuota[name] = q
		}
	}
	s.quotaMu.Unlock()

	if h := s.getHealth(); h != nil {
		h.mu.Lock()
		for _, e := range h.entries {
			if e.provider == "" || e.model == "" || !now.Before(e.until) {
				continue
			}
			out.Cooldowns = append(out.Cooldowns, persistedCooldown{
				Provider: e.provider, Model: e.model, Failures: e.failures,
				Until: e.until.UTC(), LastStatus: e.lastStatus, Reason: e.reason,
			})
		}
		for _, pe := range h.providerCooldown {
			if pe.provider == "" || !now.Before(pe.until) {
				continue
			}
			out.ProviderCooldowns = append(out.ProviderCooldowns, persistedProviderCooldown{
				Provider: pe.provider, Failures: pe.failures,
				Until: pe.until.UTC(), LastStatus: pe.lastStatus, Reason: pe.reason,
			})
		}
		h.mu.Unlock()
		sort.Slice(out.Cooldowns, func(i, j int) bool {
			if out.Cooldowns[i].Provider != out.Cooldowns[j].Provider {
				return out.Cooldowns[i].Provider < out.Cooldowns[j].Provider
			}
			return out.Cooldowns[i].Model < out.Cooldowns[j].Model
		})
		sort.Slice(out.ProviderCooldowns, func(i, j int) bool {
			return out.ProviderCooldowns[i].Provider < out.ProviderCooldowns[j].Provider
		})
	}

	s.keysMu.Lock()
	for slot, until := range s.keyCooldown {
		if !now.Before(until) {
			continue
		}
		provider, rawIdx, ok := strings.Cut(slot, "#")
		if !ok || provider == "" {
			continue
		}
		idx, err := strconv.Atoi(rawIdx)
		if err != nil || idx < 0 {
			continue
		}
		out.KeyCooldowns = append(out.KeyCooldowns, persistedKeyCooldown{
			Provider: provider, Index: idx, Until: until.UTC(),
		})
	}
	s.keysMu.Unlock()
	sort.Slice(out.KeyCooldowns, func(i, j int) bool {
		if out.KeyCooldowns[i].Provider != out.KeyCooldowns[j].Provider {
			return out.KeyCooldowns[i].Provider < out.KeyCooldowns[j].Provider
		}
		return out.KeyCooldowns[i].Index < out.KeyCooldowns[j].Index
	})

	s.breakMu.Lock()
	for key, list := range s.streamBreaks {
		provider, model, ok := strings.Cut(key, "\x00")
		if !ok {
			continue
		}
		var active []time.Time
		for _, t := range list {
			if now.Sub(t) < streamBreakWindow {
				active = append(active, t.UTC())
			}
		}
		if len(active) == 0 {
			continue
		}
		if out.StreamBreaks == nil {
			out.StreamBreaks = map[string]map[string][]time.Time{}
		}
		if out.StreamBreaks[provider] == nil {
			out.StreamBreaks[provider] = map[string][]time.Time{}
		}
		out.StreamBreaks[provider][model] = active
	}
	s.breakMu.Unlock()
	return out
}

func (s *Server) applyState(ps persistedState, now time.Time) {
	now = now.UTC()
	today := now.Format("2006-01-02")

	s.quotaMu.Lock()
	if ps.LoadDay == today {
		s.loadDay = today
		s.providerLoad = map[string]int64{}
		s.modelLoad = map[string]int64{}
		for name, count := range ps.ProviderLoad {
			if count > 0 {
				s.providerLoad[name] = count
			}
		}
		for provider, models := range ps.ModelLoad {
			for model, count := range models {
				if count > 0 {
					s.modelLoad[healthKey(candidate{provider: provider, model: model})] = count
				}
			}
		}
	}
	minStart := now.Truncate(time.Minute)
	dayStart := now.Truncate(24 * time.Hour)
	for name, q := range ps.ProviderQuota {
		st := &providerQuotaState{minuteStart: minStart, dayStart: dayStart}
		if q.MinuteStart.Equal(minStart) && q.MinuteCount > 0 {
			st.minuteCount = q.MinuteCount
		}
		if q.DayStart.Equal(dayStart) && q.DayCount > 0 {
			st.dayCount = q.DayCount
		}
		if st.minuteCount > 0 || st.dayCount > 0 {
			s.quotaStates[name] = st
		}
	}
	s.quotaMu.Unlock()

	if h := s.getHealth(); h != nil {
		h.mu.Lock()
		for _, e := range ps.Cooldowns {
			if e.Provider == "" || e.Model == "" || !e.Until.After(now) {
				continue
			}
			failures := e.Failures
			if failures < 1 {
				failures = 1
			}
			h.entries[healthKey(candidate{provider: e.Provider, model: e.Model})] = healthEntry{
				provider: e.Provider, model: e.Model, failures: failures,
				until: e.Until, lastStatus: e.LastStatus, reason: e.Reason,
			}
		}
		for _, pe := range ps.ProviderCooldowns {
			if pe.Provider == "" || !pe.Until.After(now) {
				continue
			}
			failures := pe.Failures
			if failures < 1 {
				failures = 1
			}
			h.providerCooldown[pe.Provider] = providerCooldownEntry{
				provider: pe.Provider, failures: failures,
				until: pe.Until, lastStatus: pe.LastStatus, reason: pe.Reason,
			}
		}
		h.mu.Unlock()
	}

	s.keysMu.Lock()
	for _, kc := range ps.KeyCooldowns {
		if kc.Provider == "" || kc.Index < 0 || !kc.Until.After(now) {
			continue
		}
		s.keyCooldown[keySlot(kc.Provider, kc.Index)] = kc.Until
	}
	s.keysMu.Unlock()

	s.breakMu.Lock()
	cutoff := now.Add(-streamBreakWindow)
	for provider, models := range ps.StreamBreaks {
		for model, times := range models {
			var active []time.Time
			for _, t := range times {
				if t.After(cutoff) && !t.After(now) {
					active = append(active, t)
				}
			}
			if len(active) > 0 {
				s.streamBreaks[healthKey(candidate{provider: provider, model: model})] = active
			}
		}
	}
	s.breakMu.Unlock()
}

func (s *Server) loadStateFrom(path string, now time.Time) {
	// #nosec G304 -- state file path is an operator-configured local path.
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		s.log.Warn("state file unreadable; starting clean", "op", "state", "path", path, "error", err.Error())
		return
	}
	var ps persistedState
	if err := json.Unmarshal(data, &ps); err != nil {
		s.log.Warn("state file ignored", "op", "state", "path", path, "error", err.Error())
		return
	}
	if ps.Version != stateSchemaVersion {
		s.log.Warn("state file ignored", "op", "state", "path", path, "reason", "unsupported version", "version", ps.Version)
		return
	}
	s.applyState(ps, now)
	s.log.Info("state loaded", "op", "state", "path", path,
		"cooldowns", len(ps.Cooldowns), "provider_cooldowns", len(ps.ProviderCooldowns),
		"key_cooldowns", len(ps.KeyCooldowns),
		"provider_quota", len(ps.ProviderQuota), "providers_loaded", len(ps.ProviderLoad))
}

// flushState writes the current operational snapshot atomically. force=false
// skips the write when nothing changed since the last flush.
func (s *Server) flushState(force bool) error {
	s.stateSaveMu.Lock()
	defer s.stateSaveMu.Unlock()
	path := s.currentCfg().Server.StateFile
	if path == "" {
		return nil
	}
	if force {
		s.stateDirty.Store(false)
	} else if !s.stateDirty.Swap(false) {
		return nil
	}
	ps := s.snapshotState(s.now())
	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		s.stateDirty.Store(true)
		return fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			s.stateDirty.Store(true)
			return fmt.Errorf("create state dir: %w", err)
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		s.stateDirty.Store(true)
		return fmt.Errorf("write state temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		s.stateDirty.Store(true)
		return fmt.Errorf("replace state: %w", err)
	}
	return nil
}

// FlushState persists the current operational state immediately.
func (s *Server) FlushState() error {
	return s.flushState(true)
}

// StartStatePersistence starts a background loop that periodically saves dirty
// operational state. The returned stop function stops the loop and performs a
// final flush. When server.state_file is empty it is a no-op.
func (s *Server) StartStatePersistence(ctx context.Context, interval time.Duration) func() {
	if s.currentCfg().Server.StateFile == "" {
		return func() {}
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	// Lifecycle: exits when loopCtx is canceled; stop waits for done.
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				if err := s.flushState(false); err != nil {
					s.log.Warn("state flush failed", "op", "state", "error", err.Error())
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
		if err := s.FlushState(); err != nil {
			s.log.Warn("state flush failed", "op", "state", "error", err.Error())
		}
	}
}
