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

func TestSpringSettlesRetargetsVelocityAndReducedMotion(t *testing.T) {
	tl := NewTimeline()
	now := time.Unix(10, 0)
	tl.SpringTo("drawer", 0, 100, SpringSnappy, now)
	if !tl.Active() {
		t.Fatal("expected active spring")
	}
	now = now.Add(48 * time.Millisecond)
	if !tl.Tick(now) {
		t.Fatal("expected spring progress after 48ms")
	}
	mid := tl.Value("drawer", 0)
	vel := tl.Velocity("drawer")
	if mid <= 0 || mid >= 100 || vel <= 0 {
		t.Fatalf("expected positive mid-flight position & velocity, got val=%v vel=%v", mid, vel)
	}

	// Retargeting mid-flight preserves momentum (velocity continuity).
	tl.SpringTo("drawer", 0, 40, SpringSnappy, now)
	if tl.Velocity("drawer") != vel {
		t.Fatalf("expected preserved velocity %v on retarget, got %v", vel, tl.Velocity("drawer"))
	}

	for range 120 {
		now = now.Add(16 * time.Millisecond)
		tl.Tick(now)
	}
	if tl.Active() || tl.Value("drawer", -1) != 40 {
		t.Fatalf("expected settled spring at 40, got active=%v val=%v", tl.Active(), tl.Value("drawer", -1))
	}

	// ReducedMotion snaps instantly with zero ticks.
	tl.SetReducedMotion(true)
	tl.SpringTo("drawer", 40, 200, SpringGentle, now)
	tl.Start("fade", 0, 1, 300*time.Millisecond, OutCubic, now)
	if tl.Active() || tl.Value("drawer", 0) != 200 || tl.Value("fade", 0) != 1 {
		t.Fatalf("ReducedMotion failed to snap: active=%v drawer=%v fade=%v", tl.Active(), tl.Value("drawer", 0), tl.Value("fade", 0))
	}
}
