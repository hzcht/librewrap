package budget

import "testing"

func TestUpdateLimits(t *testing.T) {
	g := newTestGuard(t, 1.0, 2.0)
	g.UpdateLimits(10.0, 20.0)
	st := g.Status()
	if st.DailyLimit != 10.0 || st.MonthlyLimit != 20.0 {
		t.Fatalf("status after UpdateLimits = %+v", st)
	}
	if !g.Reserve(5.0) {
		t.Fatal("reserve after raising limits must pass")
	}
}
