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

// SpringConfig parameterizes a damped harmonic oscillator for physically natural
// UI motion with continuous velocity across mid-flight target changes.
type SpringConfig struct {
	Stiffness float32 // Hooke spring constant (k); default 260
	Damping   float32 // Viscous damping coefficient (c); default 30
	Mass      float32 // Oscillator mass (m); default 1
	Precision float32 // Position/velocity rest epsilon; default 0.004
}

var (
	// SpringSnappy settles briskly near critical damping (modals, meters, indicators).
	SpringSnappy = SpringConfig{Stiffness: 320, Damping: 34, Mass: 1, Precision: 0.004}
	// SpringGentle gives a calm, weighted slide (drawers, split panes, scroll thumbs).
	SpringGentle = SpringConfig{Stiffness: 180, Damping: 26, Mass: 1, Precision: 0.004}
	// SpringBouncy introduces a subtle tactile overshoot (pills, focus highlights).
	SpringBouncy = SpringConfig{Stiffness: 280, Damping: 18, Mass: 1, Precision: 0.004}
)

func (c SpringConfig) normalized() SpringConfig {
	if c.Stiffness <= 0 {
		c.Stiffness = 260
	}
	if c.Damping <= 0 {
		c.Damping = 30
	}
	if c.Mass <= 0 {
		c.Mass = 1
	}
	if c.Precision <= 0 {
		c.Precision = 0.004
	}
	return c
}

type track struct {
	isSpring bool
	from     float32
	to       float32
	value    float32
	velocity float32
	spring   SpringConfig
	started  time.Time
	lastTick time.Time
	duration time.Duration
	ease     Ease
	done     bool
}

// Timeline manages named numeric tweens and spring simulations for smooth terminal
// animations. When Active() is false, the app loop sleeps completely at 0% CPU.
type Timeline struct {
	tracks        map[string]*track
	reducedMotion bool
}

// NewTimeline allocates a Timeline scheduler.
func NewTimeline() *Timeline {
	return &Timeline{tracks: make(map[string]*track, 8)}
}

// SetReducedMotion causes subsequent Start/To/SpringTo animations to snap instantly
// to their targets without intermediate ticks (respecting accessibility preferences).
func (tl *Timeline) SetReducedMotion(on bool) {
	tl.reducedMotion = on
	if on {
		for _, tr := range tl.tracks {
			tr.value = tr.to
			tr.velocity = 0
			tr.done = true
		}
	}
}

// ReducedMotion reports whether instant target snapping is currently active.
func (tl *Timeline) ReducedMotion() bool { return tl.reducedMotion }

// Start begins (or retargets) a named eased tween from `from` to `to`.
func (tl *Timeline) Start(name string, from, to float32, duration time.Duration, ease Ease, now time.Time) {
	if ease == nil {
		ease = OutCubic
	}
	if tl.reducedMotion || duration <= 0 || from == to {
		tl.tracks[name] = &track{from: to, to: to, value: to, started: now, lastTick: now, ease: ease, done: true}
		return
	}
	tl.tracks[name] = &track{
		from:     from,
		to:       to,
		value:    from,
		started:  now,
		lastTick: now,
		duration: duration,
		ease:     ease,
	}
}

// To animates a named track from its current value (or fallback if absent) to target.
func (tl *Timeline) To(name string, fallback, target float32, duration time.Duration, ease Ease, now time.Time) {
	cur := tl.Value(name, fallback)
	tl.Start(name, cur, target, duration, ease, now)
}

// SpringTo drives a named track toward target using a damped spring, preserving any
// in-flight velocity when retargeted mid-animation.
func (tl *Timeline) SpringTo(name string, fallback, target float32, cfg SpringConfig, now time.Time) {
	cfg = cfg.normalized()
	if tl.reducedMotion {
		tl.tracks[name] = &track{isSpring: true, to: target, value: target, spring: cfg, lastTick: now, done: true}
		return
	}
	cur := fallback
	var vel float32
	if prev, ok := tl.tracks[name]; ok {
		cur = prev.value
		if prev.isSpring && !prev.done {
			vel = prev.velocity
		}
	}
	if abs32(target-cur) <= cfg.Precision && abs32(vel) <= cfg.Precision {
		tl.tracks[name] = &track{isSpring: true, to: target, value: target, spring: cfg, lastTick: now, done: true}
		return
	}
	tl.tracks[name] = &track{
		isSpring: true,
		from:     cur,
		to:       target,
		value:    cur,
		velocity: vel,
		spring:   cfg,
		started:  now,
		lastTick: now,
	}
}

// Tick advances all active tweens and springs to `now` and reports whether any value changed.
func (tl *Timeline) Tick(now time.Time) bool {
	changed := false
	for _, tr := range tl.tracks {
		if tr.done {
			continue
		}
		if tr.isSpring {
			if stepSpring(tr, now) {
				changed = true
			}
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

func stepSpring(tr *track, now time.Time) bool {
	dt := now.Sub(tr.lastTick).Seconds()
	if dt <= 0 {
		return false
	}
	tr.lastTick = now
	// Clamp huge frame pauses (e.g. laptop wake) so integration stays bounded and stable.
	if dt > 0.1 {
		dt = 0.1
	}
	const maxStep = 0.004 // 250 Hz substeps keep semi-implicit Euler unconditionally crisp
	prevVal := tr.value
	x := float64(tr.value)
	v := float64(tr.velocity)
	target := float64(tr.to)
	k := float64(tr.spring.Stiffness)
	c := float64(tr.spring.Damping)
	invM := 1.0 / float64(tr.spring.Mass)

	for rem := dt; rem > 0; {
		h := rem
		if h > maxStep {
			h = maxStep
		}
		acc := (-k*(x-target) - c*v) * invM
		v += acc * h
		x += v * h
		rem -= h
	}

	eps := float64(tr.spring.Precision)
	if math.Abs(x-target) <= eps && math.Abs(v) <= eps {
		tr.value = tr.to
		tr.velocity = 0
		tr.done = true
	} else {
		tr.value = float32(x)
		tr.velocity = float32(v)
	}
	return tr.value != prevVal
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// Active reports whether at least one tween or spring is still in flight.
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

// Velocity returns the current spring velocity of a named track (0 for tweens or idle tracks).
func (tl *Timeline) Velocity(name string) float32 {
	if tr, ok := tl.tracks[name]; ok && tr.isSpring && !tr.done {
		return tr.velocity
	}
	return 0
}

// Delete removes a completed or unused track.
func (tl *Timeline) Delete(name string) {
	delete(tl.tracks, name)
}
