package state

import (
	"fmt"
	"testing"
)

func TestSignalDiamondGlitchFreeAndBatch(t *testing.T) {
	a := New(1)
	b := Derive(func() int { return a.Get() * 2 })
	c := Derive(func() int { return a.Get() * 10 })
	d := Derive(func() int { return b.Get() + c.Get() })

	var observed []int
	dispose := Effect(func() func() {
		observed = append(observed, d.Get())
		return nil
	})
	defer dispose()

	a.Set(2)
	a.Set(2) // primitive auto-dedup: must not re-fire!
	Batch(func() {
		a.Set(3)
		a.Set(4)
		a.Set(5)
	})

	want := "[12 24 60]"
	if fmt.Sprint(observed) != want {
		t.Fatalf("observed = %v, want %s (glitch or missed batch coalescing)", observed, want)
	}
}

func TestDynamicBranchTrackingAndScopeDisposal(t *testing.T) {
	flag := New(true)
	left := New("L1")
	right := New("R1")

	var out []string
	var cleanups int
	sc := NewScope()
	sc.Effect(func() func() {
		if flag.Get() {
			out = append(out, left.Get())
		} else {
			out = append(out, right.Get())
		}
		return func() { cleanups++ }
	})

	if left.SubscriberCount() != 1 || right.SubscriberCount() != 0 {
		t.Fatalf("unexpected initial subs: left=%d right=%d", left.SubscriberCount(), right.SubscriberCount())
	}

	flag.Set(false) // switches dependency from left -> right
	if left.SubscriberCount() != 0 || right.SubscriberCount() != 1 {
		t.Fatalf("failed to drop stale branch dep: left=%d right=%d", left.SubscriberCount(), right.SubscriberCount())
	}
	left.Set("L2") // must NOT trigger effect
	right.Set("R2")

	want := "[L1 R1 R2]"
	if fmt.Sprint(out) != want {
		t.Fatalf("out = %v, want %s", out, want)
	}

	sc.Dispose()
	if flag.SubscriberCount() != 0 || right.SubscriberCount() != 0 || cleanups != 3 {
		t.Fatalf("scope leaked subs or missed cleanup: flag=%d right=%d cleanups=%d",
			flag.SubscriberCount(), right.SubscriberCount(), cleanups)
	}
	right.Set("R3")
	if len(out) != 3 {
		t.Fatalf("disposed effect ran unexpectedly: %v", out)
	}
}

func TestDeriveComparablePrunesUnchangedEffects(t *testing.T) {
	n := New(1)
	positive := DeriveComparable(func() bool { return n.Get() > 0 })
	runs := 0
	dispose := Effect(func() func() {
		_ = positive.Get()
		runs++
		return nil
	})
	defer dispose()

	n.Set(2)
	n.Set(99)
	if runs != 1 {
		t.Fatalf("expected DeriveComparable to prune unchanged boolean transitions, runs=%d", runs)
	}
	n.Set(-1)
	if runs != 2 {
		t.Fatalf("expected effect to fire on sign flip, runs=%d", runs)
	}
}

func TestSliceSignalAndUntrack(t *testing.T) {
	// Must never panic when T is non-comparable (slice).
	items := New([]string{"a"})
	extra := New(10)
	runs := 0
	dispose := Effect(func() func() {
		_ = items.Get()
		_ = Untrack(func() int { return extra.Get() })
		runs++
		return nil
	})
	defer dispose()

	extra.Set(20) // untracked
	if runs != 1 {
		t.Fatalf("untracked read should not trigger effect, runs=%d", runs)
	}
	items.Set([]string{"a", "b"})
	if runs != 2 {
		t.Fatalf("slice signal update should trigger effect, runs=%d", runs)
	}
}
