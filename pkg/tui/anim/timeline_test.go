package anim

import (
	"testing"
	"time"
)

func TestTimelineCompletesAndBecomesIdle(t *testing.T) {
	tl := NewTimeline()
	t0 := time.Unix(1, 0)
	if tl.Active() {
		t.Fatal("empty timeline should be idle (0% CPU)")
	}
	tl.Start("fade", 0, 1, 200*time.Millisecond, OutCubic, t0)
	if !tl.Active() {
		t.Fatal("started timeline should be active")
	}
	if !tl.Tick(t0.Add(100 * time.Millisecond)) {
		t.Fatal("expected midpoint value change")
	}
	mid := tl.Value("fade", -1)
	if mid <= 0.5 || mid >= 1 {
		t.Fatalf("OutCubic midpoint should exceed 0.5, got %v", mid)
	}
	tl.Tick(t0.Add(250 * time.Millisecond))
	if tl.Value("fade", -1) != 1 || tl.Active() {
		t.Fatalf("expected completed idle timeline at 1, got val=%v active=%v", tl.Value("fade", -1), tl.Active())
	}
}
