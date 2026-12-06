package anim

import (
	"math"
	"time"
)

// Ease maps normalized progress t in [0, 1] to an eased output.
type Ease func(t float32) float32

func Linear(t float32) float32   { return t }
func OutQuad(t float32) float32  { return 1 - (1-t)*(1-t) }
func OutCubic(t float32) float32 { u := 1 - t; return 1 - u*u*u }
func OutQuart(t float32) float32 { u := 1 - t; return 1 - u*u*u*u }
func InOutSine(t float32) float32 {
	return float32(-(math.Cos(math.Pi*float64(t)) - 1) / 2)
}
func OutExpo(t float32) float32 {
	if t >= 1 {
		return 1
	}
	return float32(1 - math.Pow(2, -10*float64(t)))
}

type track struct {
	from     float32
	to       float32
	value    float32
	started  time.Time
	duration time.Duration
	ease     Ease
	done     bool
}

// Timeline manages named numeric tweens for smooth terminal animations (modal fade-in,
// toast opacity/slide, meter transitions). When Active() is false, the app loop sleeps
// completely at 0% CPU.
type Timeline struct {
	tracks map[string]*track
}

// NewTimeline allocates a Timeline scheduler.
func NewTimeline() *Timeline {
	return &Timeline{tracks: make(map[string]*track, 8)}
}

// Start begins (or smoothly retargets) a named tween from `from` to `to`.
func (tl *Timeline) Start(name string, from, to float32, duration time.Duration, ease Ease, now time.Time) {
	if ease == nil {
		ease = OutCubic
	}
	if duration <= 0 {
		tl.tracks[name] = &track{from: to, to: to, value: to, started: now, duration: 0, ease: ease, done: true}
		return
	}
	tl.tracks[name] = &track{
		from:     from,
		to:       to,
		value:    from,
		started:  now,
		duration: duration,
		ease:     ease,
	}
}

// To animates a named track from its current value (or fallback if absent) to target.
func (tl *Timeline) To(name string, fallback, target float32, duration time.Duration, ease Ease, now time.Time) {
	cur := tl.Value(name, fallback)
	tl.Start(name, cur, target, duration, ease, now)
}

// Tick advances all active tweens to `now` and reports whether any value changed.
func (tl *Timeline) Tick(now time.Time) bool {
	changed := false
	for _, tr := range tl.tracks {
		if tr.done {
			continue
		}
		elapsed := now.Sub(tr.started)
		if elapsed <= 0 {
			continue
		}
		if elapsed >= tr.duration {
			if tr.value != tr.to {
				tr.value = tr.to
				changed = true
			}
			tr.done = true
			continue
		}
		p := float32(elapsed) / float32(tr.duration)
		next := tr.from + (tr.to-tr.from)*tr.ease(p)
		if next != tr.value {
			tr.value = next
			changed = true
		}
	}
	return changed
}

// Active reports whether at least one tween is still in flight.
func (tl *Timeline) Active() bool {
	for _, tr := range tl.tracks {
		if !tr.done {
			return true
		}
	}
	return false
}

// Value returns the current interpolated value of a named track, or fallback if unset.
func (tl *Timeline) Value(name string, fallback float32) float32 {
	if tr, ok := tl.tracks[name]; ok {
		return tr.value
	}
	return fallback
}

// Delete removes a completed or unused track.
func (tl *Timeline) Delete(name string) {
	delete(tl.tracks, name)
}
