package proxy

import (
	"math"
	"sort"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

// providerQuotaState holds proactive local counters for provider rate guards.
// Counters use fixed UTC minute/day windows and are in-memory only.
type providerQuotaState struct {
	minuteStart time.Time
	minuteCount int
	dayStart    time.Time
	dayCount    int
}

// providerQuotaInfo is the read-only /stats view of proactive provider quotas.
type providerQuotaInfo struct {
	RequestsPerMinute    int    `json:"requests_per_minute"`
	MaxRequestsPerMinute int    `json:"max_requests_per_minute,omitempty"`
	RequestsPerDay       int    `json:"requests_per_day"`
	MaxRequestsPerDay    int    `json:"max_requests_per_day,omitempty"`
	MinuteResetsInSec    int    `json:"minute_resets_in_sec,omitempty"`
	DayResetsInSec       int    `json:"day_resets_in_sec,omitempty"`
	RateLimitRemaining   string `json:"rate_limit_remaining,omitempty"`
	RateLimitReset       string `json:"rate_limit_reset,omitempty"`
}

func (s *Server) recordRateHint(provider, remaining, reset string) {
	if remaining == "" && reset == "" {
		return
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	prev := s.rateHints[provider]
	if remaining == "" {
		remaining = prev.Remaining
	}
	if reset == "" {
		reset = prev.Reset
	}
	s.rateHints[provider] = rateHint{Remaining: remaining, Reset: reset}
}

func (s *Server) rateHint(provider string) (rateHint, bool) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	h, ok := s.rateHints[provider]
	return h, ok
}

func (s *Server) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Server) ensureLoadDayLocked(now time.Time) {
	day := now.UTC().Format("2006-01-02")
	if s.loadDay == day {
		return
	}
	s.loadDay = day
	for name := range s.providerLoad {
		s.providerLoad[name] = 0
	}
	for key := range s.modelLoad {
		s.modelLoad[key] = 0
	}
}

// recordAttemptLoad increments UTC-day provider/model attempt counters used
// by the balanced strategy. It counts upstream attempts, including failures.
func (s *Server) recordAttemptLoad(provider, model string, now time.Time) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	s.ensureLoadDayLocked(now)
	s.providerLoad[provider]++
	s.modelLoad[healthKey(candidate{provider: provider, model: model})]++
	s.markStateDirty()
}

type poolSortData struct {
	priorities   map[string]int
	provLoad     map[string]int64
	modLoad      map[string]int64
	provFrac     map[string]float64
	provHeadroom map[string]float64
	provReset    map[string]int
}

func (s *Server) snapshotPoolSortData(cands []candidate, alias *config.Alias, cfg *config.Config) poolSortData {
	d := poolSortData{
		priorities:   make(map[string]int, len(alias.Pool)),
		provLoad:     make(map[string]int64, len(cands)),
		modLoad:      make(map[string]int64, len(cands)),
		provFrac:     make(map[string]float64, len(cands)),
		provHeadroom: make(map[string]float64, len(cands)),
		provReset:    make(map[string]int, len(cands)),
	}
	for _, e := range alias.Pool {
		d.priorities[healthKey(candidate{provider: e.Provider, model: e.Model})] = e.Priority
	}
	now := s.now()
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	s.ensureLoadDayLocked(now)
	for _, c := range cands {
		key := healthKey(c)
		d.provLoad[c.provider] = s.providerLoad[c.provider]
		d.modLoad[key] = s.modelLoad[key]
		if _, ok := d.provFrac[c.provider]; !ok {
			frac := 1.0
			resetSec := 1 << 30
			if prov := cfg.Providers[c.provider]; prov != nil {
				q := s.quotaStateLocked(c.provider, now)
				if prov.MaxRequestsPerDay > 0 {
					if f := float64(prov.MaxRequestsPerDay-q.dayCount) / float64(prov.MaxRequestsPerDay); f < frac {
						frac = f
					}
					if q.dayCount > 0 {
						if r := int(math.Ceil(q.dayStart.Add(24 * time.Hour).Sub(now).Seconds())); r > 0 && r < resetSec {
							resetSec = r
						}
					}
				}
				if prov.MaxRequestsPerMinute > 0 {
					if f := float64(prov.MaxRequestsPerMinute-q.minuteCount) / float64(prov.MaxRequestsPerMinute); f < frac {
						frac = f
					}
					if q.minuteCount > 0 {
						if r := int(math.Ceil(q.minuteStart.Add(time.Minute).Sub(now).Seconds())); r > 0 && r < resetSec {
							resetSec = r
						}
					}
				}
			}
			if frac < 0 {
				frac = 0
			}
			d.provFrac[c.provider] = frac
			inflight := 0.0
			if st := s.currentState(); st != nil {
				if sem := st.provSem[c.provider]; sem != nil && cap(sem) > 0 {
					inflight = float64(len(sem)) / float64(cap(sem))
				}
			}
			headroom := frac * (1 - inflight)
			if headroom < 0 {
				headroom = 0
			}
			d.provHeadroom[c.provider] = headroom
			if hint, ok := s.rateHint(c.provider); ok {
				if reset := parseResetValue(hint.Reset, now); reset > 0 {
					if r := int(math.Ceil(reset.Seconds())); r > 0 && r < resetSec {
						resetSec = r
					}
				}
			}
			d.provReset[c.provider] = resetSec
		}
	}
	return d
}

// sortBalanced orders candidates for the balanced strategy: lower priority
// numbers stay first, then providers with fewer attempts today, then models
// with fewer attempts today. Equal scores keep config order (stable sort).
func (s *Server) sortBalanced(cands []candidate, alias *config.Alias, cfg *config.Config) {
	if len(cands) < 2 {
		return
	}
	d := s.snapshotPoolSortData(cands, alias, cfg)
	sort.SliceStable(cands, func(i, j int) bool {
		ki, kj := healthKey(cands[i]), healthKey(cands[j])
		pi, pj := d.priorities[ki], d.priorities[kj]
		if pi != pj {
			return pi < pj
		}
		fi, fj := d.provFrac[cands[i].provider], d.provFrac[cands[j].provider]
		if fi != fj {
			return fi > fj
		}
		li, lj := d.provLoad[cands[i].provider], d.provLoad[cands[j].provider]
		if li != lj {
			return li < lj
		}
		return d.modLoad[ki] < d.modLoad[kj]
	})
}

// sortCost orders candidates by catalog input price (then output price),
// keeping unknown prices last. Lower priority numbers stay first, and free
// pools (all zero prices) tie-break on the same provider headroom/load data as
// balanced.
func (s *Server) sortCost(cands []candidate, alias *config.Alias, cfg *config.Config) {
	if len(cands) < 2 {
		return
	}
	d := s.snapshotPoolSortData(cands, alias, cfg)
	price := func(c candidate) (in, out float64, known bool) {
		prov := cfg.Providers[c.provider]
		if prov == nil {
			return 0, 0, false
		}
		mdl := prov.Models[c.model]
		if mdl == nil {
			return 0, 0, false
		}
		return mdl.CostPer1MInput, mdl.CostPer1MOutput, true
	}
	sort.SliceStable(cands, func(i, j int) bool {
		ki, kj := healthKey(cands[i]), healthKey(cands[j])
		pi, pj := d.priorities[ki], d.priorities[kj]
		if pi != pj {
			return pi < pj
		}
		ini, outi, oki := price(cands[i])
		inj, outj, okj := price(cands[j])
		if oki != okj {
			return oki
		}
		if oki && ini != inj {
			return ini < inj
		}
		if oki && outi != outj {
			return outi < outj
		}
		fi, fj := d.provFrac[cands[i].provider], d.provFrac[cands[j].provider]
		if fi != fj {
			return fi > fj
		}
		li, lj := d.provLoad[cands[i].provider], d.provLoad[cands[j].provider]
		if li != lj {
			return li < lj
		}
		return d.modLoad[ki] < d.modLoad[kj]
	})
}

// sortHeadroom orders candidates by leftover quota multiplied by
// (1 - in-flight fraction), within priority tiers. It is the explicit
// scarcity-aware strategy name for proactive quota and concurrency pressure.
func (s *Server) sortHeadroom(cands []candidate, alias *config.Alias, cfg *config.Config) {
	if len(cands) < 2 {
		return
	}
	d := s.snapshotPoolSortData(cands, alias, cfg)
	sort.SliceStable(cands, func(i, j int) bool {
		ki, kj := healthKey(cands[i]), healthKey(cands[j])
		pi, pj := d.priorities[ki], d.priorities[kj]
		if pi != pj {
			return pi < pj
		}
		hi, hj := d.provHeadroom[cands[i].provider], d.provHeadroom[cands[j].provider]
		if hi != hj {
			return hi > hj
		}
		fi, fj := d.provFrac[cands[i].provider], d.provFrac[cands[j].provider]
		if fi != fj {
			return fi > fj
		}
		li, lj := d.provLoad[cands[i].provider], d.provLoad[cands[j].provider]
		if li != lj {
			return li < lj
		}
		return d.modLoad[ki] < d.modLoad[kj]
	})
}

// sortResetAware orders by priority, remaining quota fraction, then nearest
// known quota reset (proactive minute/day windows and passive rate-limit reset
// hints), then load. It keeps providers with equal headroom whose quota resets
// sooner ahead of ones parked for a long window.
func (s *Server) sortResetAware(cands []candidate, alias *config.Alias, cfg *config.Config) {
	if len(cands) < 2 {
		return
	}
	d := s.snapshotPoolSortData(cands, alias, cfg)
	sort.SliceStable(cands, func(i, j int) bool {
		ki, kj := healthKey(cands[i]), healthKey(cands[j])
		pi, pj := d.priorities[ki], d.priorities[kj]
		if pi != pj {
			return pi < pj
		}
		fi, fj := d.provFrac[cands[i].provider], d.provFrac[cands[j].provider]
		if fi != fj {
			return fi > fj
		}
		ri, rj := d.provReset[cands[i].provider], d.provReset[cands[j].provider]
		if ri != rj {
			return ri < rj
		}
		li, lj := d.provLoad[cands[i].provider], d.provLoad[cands[j].provider]
		if li != lj {
			return li < lj
		}
		return d.modLoad[ki] < d.modLoad[kj]
	})
}

type p2cProviderStats struct {
	ttft     float64
	hasTTFT  bool
	success  float64
	attempts int64
}

// sortP2C repeatedly draws two candidates and promotes the better one by
// observed success ratio, then observed TTFT. With two candidates the choice is
// deterministic; with more candidates it is randomized (power of two choices).
func (s *Server) sortP2C(cands []candidate) {
	if len(cands) < 2 {
		return
	}
	stats := s.stats.providerP2CStats()
	remaining := append([]candidate{}, cands...)
	ordered := make([]candidate, 0, len(cands))
	for len(remaining) > 1 {
		i, j := randomPair(len(remaining))
		winner := i
		if p2cBetter(stats[remaining[j].provider], stats[remaining[i].provider]) {
			winner = j
		}
		ordered = append(ordered, remaining[winner])
		remaining = append(remaining[:winner], remaining[winner+1:]...)
	}
	if len(remaining) == 1 {
		ordered = append(ordered, remaining[0])
	}
	copy(cands, ordered)
}

func p2cBetter(a, b p2cProviderStats) bool {
	if a.attempts == 0 && b.attempts > 0 {
		return false
	}
	if b.attempts == 0 && a.attempts > 0 {
		return true
	}
	if a.success != b.success {
		return a.success > b.success
	}
	if a.hasTTFT != b.hasTTFT {
		return a.hasTTFT
	}
	if a.hasTTFT && a.ttft != b.ttft {
		return a.ttft < b.ttft
	}
	return false
}

func randomPair(n int) (int, int) {
	a := int(randomFloat() * float64(n))
	if a >= n {
		a = n - 1
	}
	if a < 0 {
		a = 0
	}
	b := int(randomFloat() * float64(n-1))
	if b >= n-1 {
		b = n - 2
	}
	if b < 0 {
		b = 0
	}
	if b >= a {
		b++
	}
	return a, b
}

// sortLatency orders candidates by observed average provider TTFT. Providers
// without samples stay after measured ones and keep their config order.
func (s *Server) sortLatency(cands []candidate) {
	if len(cands) < 2 {
		return
	}
	avgs := s.stats.providerAverageTTFT()
	sort.SliceStable(cands, func(i, j int) bool {
		ai, aok := avgs[cands[i].provider]
		aj, ajok := avgs[cands[j].provider]
		if aok != ajok {
			return aok
		}
		if aok && ajok && ai != aj {
			return ai < aj
		}
		return false
	})
}

func (s *Server) quotaStateLocked(provider string, now time.Time) *providerQuotaState {
	st := s.quotaStates[provider]
	if st == nil {
		st = &providerQuotaState{}
		s.quotaStates[provider] = st
	}
	minStart := now.UTC().Truncate(time.Minute)
	if !st.minuteStart.Equal(minStart) {
		st.minuteStart = minStart
		st.minuteCount = 0
	}
	dayStart := now.UTC().Truncate(24 * time.Hour)
	if !st.dayStart.Equal(dayStart) {
		st.dayStart = dayStart
		st.dayCount = 0
	}
	return st
}

func quotaBlockCheck(st *providerQuotaState, prov *config.Provider, now time.Time) (bool, time.Duration) {
	var blocked bool
	var wait time.Duration
	if prov.MaxRequestsPerMinute > 0 && st.minuteCount >= prov.MaxRequestsPerMinute {
		blocked = true
		if d := st.minuteStart.Add(time.Minute).Sub(now); d > wait {
			wait = d
		}
	}
	if prov.MaxRequestsPerDay > 0 && st.dayCount >= prov.MaxRequestsPerDay {
		blocked = true
		if d := st.dayStart.Add(24 * time.Hour).Sub(now); d > wait {
			wait = d
		}
	}
	if blocked && wait <= 0 {
		wait = time.Second
	}
	return blocked, wait
}

// quotaBlocked reports whether a provider already reached its configured
// proactive minute/day request limits. It does not mutate counters.
func (s *Server) quotaBlocked(provider string, prov *config.Provider, now time.Time) (bool, time.Duration) {
	if prov == nil || (prov.MaxRequestsPerMinute == 0 && prov.MaxRequestsPerDay == 0) {
		return false, 0
	}
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	st := s.quotaStateLocked(provider, now)
	return quotaBlockCheck(st, prov, now)
}

// takeProviderQuota atomically checks the provider guard and consumes one
// request slot when allowed. Returns the wait time when blocked.
func (s *Server) takeProviderQuota(provider string, prov *config.Provider, now time.Time) (bool, time.Duration) {
	if prov == nil {
		return false, 0
	}
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	st := s.quotaStateLocked(provider, now)
	if blocked, wait := quotaBlockCheck(st, prov, now); blocked {
		return false, wait
	}
	st.minuteCount++
	st.dayCount++
	s.markStateDirty()
	return true, 0
}

// filterByProviderQuota removes candidates whose provider reached its
// proactive limits. When every candidate is blocked it returns allBlocked with
// the earliest reset delay (like allCooling) so the request fails fast with 429.
func (s *Server) filterByProviderQuota(cfg *config.Config, cands []candidate) ([]candidate, cooldownStatus, bool) {
	now := s.now()
	available := make([]candidate, 0, len(cands))
	blockedAny := false
	var earliest time.Duration
	for _, c := range cands {
		prov := cfg.Providers[c.provider]
		blocked, wait := s.quotaBlocked(c.provider, prov, now)
		if blocked {
			blockedAny = true
			if earliest == 0 || wait < earliest {
				earliest = wait
			}
			continue
		}
		available = append(available, c)
	}
	if len(available) == 0 && blockedAny {
		sec := int(math.Ceil(earliest.Seconds()))
		if sec < 1 {
			sec = 1
		}
		return nil, cooldownStatus{saw429: true, retryAfterSec: sec}, true
	}
	return available, cooldownStatus{}, false
}

// providerUsageSnapshot reports proactive quota usage and reset countdowns.
func (s *Server) providerUsageSnapshot(cfg *config.Config) map[string]providerQuotaInfo {
	now := s.now()
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	out := make(map[string]providerQuotaInfo, len(cfg.Providers))
	for name, prov := range cfg.Providers {
		if prov == nil {
			continue
		}
		st := s.quotaStates[name]
		info := providerQuotaInfo{
			MaxRequestsPerMinute: prov.MaxRequestsPerMinute,
			MaxRequestsPerDay:    prov.MaxRequestsPerDay,
		}
		if hint, ok := s.rateHint(name); ok {
			info.RateLimitRemaining = hint.Remaining
			info.RateLimitReset = hint.Reset
		}
		if st != nil {
			// Normalize window counters without creating state for idle providers.
			minStart := now.UTC().Truncate(time.Minute)
			dayStart := now.UTC().Truncate(24 * time.Hour)
			if st.minuteStart.Equal(minStart) {
				info.RequestsPerMinute = st.minuteCount
			}
			if st.dayStart.Equal(dayStart) {
				info.RequestsPerDay = st.dayCount
			}
			if prov.MaxRequestsPerMinute > 0 && info.RequestsPerMinute > 0 {
				info.MinuteResetsInSec = int(math.Ceil(minStart.Add(time.Minute).Sub(now).Seconds()))
			}
			if prov.MaxRequestsPerDay > 0 && info.RequestsPerDay > 0 {
				info.DayResetsInSec = int(math.Ceil(dayStart.Add(24 * time.Hour).Sub(now).Seconds()))
			}
		}
		if prov.MaxRequestsPerMinute > 0 || prov.MaxRequestsPerDay > 0 || info.RequestsPerMinute > 0 || info.RequestsPerDay > 0 || info.RateLimitRemaining != "" {
			out[name] = info
		}
	}
	return out
}
