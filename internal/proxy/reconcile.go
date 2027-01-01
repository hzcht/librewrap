package proxy

import (
	"context"
	"time"
)

// StartBudgetReconcile periodically rebuilds in-memory reservations from the
// durable pending entries so long-running processes detect drift without waiting
// for a restart. The returned stop function cancels the loop and waits for it.
func (s *Server) StartBudgetReconcile(ctx context.Context, interval time.Duration) func() {
	if s.guard == nil {
		return func() {}
	}
	if interval <= 0 {
		interval = time.Hour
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
				drift, err := s.guard.Reconcile()
				if err != nil {
					s.log.Warn("budget reconcile failed", "op", "budget", "error", err.Error())
					continue
				}
				if drift > 0 {
					s.log.Warn("budget in-memory reservations reconciled", "op", "budget", "drift", drift)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
