package proxy

import (
	"crypto/sha256"
	"encoding/binary"
	"sort"
)

// rendezvousScore ranks a candidate for a session key. The highest score wins,
// so every instance computes the same order from live candidates without
// shared or persistent state.
func rendezvousScore(sessionKey string, c candidate) uint64 {
	sum := sha256.Sum256([]byte(sessionKey + "\x00" + c.provider + "\x00" + c.model))
	return binary.BigEndian.Uint64(sum[:8])
}

func sortRendezvous(cands []candidate, sessionKey string) {
	if len(cands) < 2 || sessionKey == "" {
		return
	}
	type scored struct {
		c     candidate
		score uint64
	}
	items := make([]scored, len(cands))
	for i, c := range cands {
		items[i] = scored{c: c, score: rendezvousScore(sessionKey, c)}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		if items[i].c.provider != items[j].c.provider {
			return items[i].c.provider < items[j].c.provider
		}
		return items[i].c.model < items[j].c.model
	})
	for i := range items {
		cands[i] = items[i].c
	}
}
