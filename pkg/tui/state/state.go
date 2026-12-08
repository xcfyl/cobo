// Package state provides fine-grained, glitch-free reactive primitives (Signal,
// Computed, Effect, Batch, Scope) for retained terminal UI trees without virtual
// DOM diffing or runtime reflection.
//
// Reactive reads and writes are designed for single-threaded UI loop ownership;
// background goroutines should publish updates via SetAsync / UpdateAsync.
package state

type subscriber interface {
	markStale()
	invalidateEffect()
}

type source interface {
	removeSub(sub subscriber)
}

type observer interface {
	subscriber
	trackSource(src source)
}

var (
	activeObs      observer
	batchDepth     int
	pendingEffects []*effectNode
)

// Equal is a generic equality predicate for comparable signal values.
func Equal[T comparable](a, b T) bool { return a == b }

func defaultEqual[T any](a, b T) bool {
	switch av := any(a).(type) {
	case bool:
		return av == any(b).(bool)
	case string:
		return av == any(b).(string)
	case int:
		return av == any(b).(int)
	case int8:
		return av == any(b).(int8)
	case int16:
		return av == any(b).(int16)
	case int32:
		return av == any(b).(int32)
	case int64:
		return av == any(b).(int64)
	case uint:
		return av == any(b).(uint)
	case uint8:
		return av == any(b).(uint8)
	case uint16:
		return av == any(b).(uint16)
	case uint32:
		return av == any(b).(uint32)
	case uint64:
		return av == any(b).(uint64)
	case float32:
		return av == any(b).(float32)
	case float64:
		return av == any(b).(float64)
	default:
		return false
	}
}

// Signal holds a mutable reactive value of type T.
// Reading with Get() inside a Computed or Effect registers an automatic subscription.
type Signal[T any] struct {
	val  T
	eq   func(a, b T) bool
	subs map[subscriber]struct{}
}

// New creates a Signal initialized to initial. Primitive types deduplicate equal
// writes automatically without reflection; pass an optional eq predicate for
// custom structs or slices.
func New[T any](initial T, eq ...func(a, b T) bool) *Signal[T] {
	var fn func(a, b T) bool
	if len(eq) > 0 {
		fn = eq[0]
	}
	return &Signal[T]{val: initial, eq: fn}
}

// NewComparable creates a Signal for any comparable type using == deduplication.
func NewComparable[T comparable](initial T) *Signal[T] {
	return &Signal[T]{val: initial, eq: Equal[T]}
}

// Get returns the current value and subscribes the active observer (if any).
func (s *Signal[T]) Get() T {
	if activeObs != nil {
		if s.subs == nil {
			s.subs = make(map[subscriber]struct{}, 4)
		}
		s.subs[activeObs] = struct{}{}
		activeObs.trackSource(s)
	}
	return s.val
}

// Peek returns the current value without registering a dependency.
func (s *Signal[T]) Peek() T { return s.val }

// Set updates the value and notifies downstream subscribers when it changed.
func (s *Signal[T]) Set(v T) {
	if s.eq != nil {
		if s.eq(s.val, v) {
			return
		}
	} else if defaultEqual(s.val, v) {
		return
	}
	s.val = v
	s.notify()
}

// ForceSet assigns v and notifies subscribers unconditionally.
func (s *Signal[T]) ForceSet(v T) {
	s.val = v
	s.notify()
}

// Update atomically reads the current value, transforms it via fn, and calls Set.
func (s *Signal[T]) Update(fn func(T) T) {
	if fn == nil {
		return
	}
	s.Set(fn(s.val))
}

// SetAsync safely schedules Set(v) onto the UI thread using post (e.g. app.Post).
func (s *Signal[T]) SetAsync(post func(func()), v T) {
	if post == nil {
		s.Set(v)
		return
	}
	post(func() { s.Set(v) })
}

// UpdateAsync safely schedules Update(fn) onto the UI thread using post.
func (s *Signal[T]) UpdateAsync(post func(func()), fn func(T) T) {
	if fn == nil {
		return
	}
	if post == nil {
		s.Update(fn)
		return
	}
	post(func() { s.Update(fn) })
}

// Subscribe invokes fn immediately with the current value and whenever s changes.
// Call the returned dispose function to unsubscribe.
func (s *Signal[T]) Subscribe(fn func(T)) func() {
	if fn == nil {
		return func() {}
	}
	return Effect(func() func() {
		fn(s.Get())
		return nil
	})
}

// SubscriberCount reports active reactive observers attached to s (for diagnostics/tests).
func (s *Signal[T]) SubscriberCount() int { return len(s.subs) }

func (s *Signal[T]) removeSub(sub subscriber) {
	delete(s.subs, sub)
}

func (s *Signal[T]) notify() {
	if len(s.subs) == 0 {
		return
	}
	Batch(func() {
		// Snapshot keys so re-entrant unsubscriptions during propagation stay safe.
		snap := make([]subscriber, 0, len(s.subs))
		for sub := range s.subs {
			snap = append(snap, sub)
		}
		for _, sub := range snap {
			sub.markStale()
		}
		for _, sub := range snap {
			sub.invalidateEffect()
		}
	})
}

// Readonly is implemented by both Signal[T] and Computed[T].
type Readonly[T any] interface {
	Get() T
	Peek() T
}

// Computed caches a lazily evaluated value derived from any number of Signals or
// other Computeds. Diamond dependencies recompute cleanly without glitches.
type Computed[T any] struct {
	fn          func() T
	eq          func(a, b T) bool
	val         T
	initialized bool
	stale       bool
	computing   bool
	deps        []source
	subs        map[subscriber]struct{}
}

// Derive creates a lazy memoized Computed value.
func Derive[T any](fn func() T, eq ...func(a, b T) bool) *Computed[T] {
	var eqFn func(a, b T) bool
	if len(eq) > 0 {
		eqFn = eq[0]
	}
	return &Computed[T]{fn: fn, eq: eqFn, stale: true}
}

// DeriveComparable creates a lazy Computed value that suppresses redundant downstream
// equality churn using ==.
func DeriveComparable[T comparable](fn func() T) *Computed[T] {
	return &Computed[T]{fn: fn, eq: Equal[T], stale: true}
}

// Get returns the up-to-date derived value and subscribes the active observer.
func (c *Computed[T]) Get() T {
	c.recomputeIfNeeded()
	if activeObs != nil {
		if c.subs == nil {
			c.subs = make(map[subscriber]struct{}, 4)
		}
		c.subs[activeObs] = struct{}{}
		activeObs.trackSource(c)
	}
	return c.val
}

// Peek returns the up-to-date derived value without subscribing the active observer.
func (c *Computed[T]) Peek() T {
	c.recomputeIfNeeded()
	return c.val
}

// Dispose detaches c from all upstream sources.
func (c *Computed[T]) Dispose() {
	c.clearDeps()
	c.stale = true
}

func (c *Computed[T]) recomputeIfNeeded() {
	if !c.stale && c.initialized {
		return
	}
	if c.computing {
		panic("state: cyclic Computed dependency detected")
	}
	c.clearDeps()
	prev := activeObs
	activeObs = c
	c.computing = true
	defer func() {
		c.computing = false
		activeObs = prev
	}()
	next := c.fn()
	c.val = next
	c.initialized = true
	c.stale = false
}

func (c *Computed[T]) clearDeps() {
	for _, d := range c.deps {
		d.removeSub(c)
	}
	c.deps = c.deps[:0]
}

func (c *Computed[T]) trackSource(src source) {
	c.deps = append(c.deps, src)
}

func (c *Computed[T]) removeSub(sub subscriber) {
	delete(c.subs, sub)
	if len(c.subs) == 0 {
		// Automatically detach upstream dependencies once no live observer remains,
		// preventing orphaned Computed nodes from pinning Signal references.
		c.clearDeps()
		c.stale = true
	}
}

func (c *Computed[T]) markStale() {
	if c.stale {
		return
	}
	c.stale = true
	for sub := range c.subs {
		sub.markStale()
	}
}

func (c *Computed[T]) invalidateEffect() {
	if len(c.subs) == 0 {
		return
	}
	// If an explicit equality predicate is set and the value didn't change, prune downstream effects.
	if c.initialized && c.eq != nil {
		old := c.val
		c.recomputeIfNeeded()
		if c.eq(old, c.val) {
			return
		}
	}
	snap := make([]subscriber, 0, len(c.subs))
	for sub := range c.subs {
		snap = append(snap, sub)
	}
	for _, sub := range snap {
		sub.invalidateEffect()
	}
}

type effectNode struct {
	fn       func() func()
	cleanup  func()
	deps     []source
	queued   bool
	disposed bool
}

// Effect runs fn immediately, automatically tracking every Signal/Computed read
// inside it, and re-runs whenever any tracked dependency changes (coalesced inside
// Batch). If fn returns a non-nil cleanup function, it runs before the next
// execution and upon disposal.
func Effect(fn func() func()) func() {
	if fn == nil {
		return func() {}
	}
	e := &effectNode{fn: fn}
	e.run()
	return e.dispose
}

func (e *effectNode) run() {
	if e.disposed {
		return
	}
	if e.cleanup != nil {
		cl := e.cleanup
		e.cleanup = nil
		cl()
	}
	e.clearDeps()
	prev := activeObs
	activeObs = e
	defer func() { activeObs = prev }()
	e.cleanup = e.fn()
}

func (e *effectNode) dispose() {
	if e.disposed {
		return
	}
	e.disposed = true
	e.queued = false
	if e.cleanup != nil {
		cl := e.cleanup
		e.cleanup = nil
		cl()
	}
	e.clearDeps()
}

func (e *effectNode) clearDeps() {
	for _, d := range e.deps {
		d.removeSub(e)
	}
	e.deps = e.deps[:0]
}

func (e *effectNode) trackSource(src source) {
	e.deps = append(e.deps, src)
}

func (e *effectNode) markStale() {}

func (e *effectNode) invalidateEffect() {
	if e.disposed || e.queued {
		return
	}
	e.queued = true
	pendingEffects = append(pendingEffects, e)
}

// Batch coalesces multiple Signal mutations so each affected Effect executes at
// most once after the outermost Batch returns. Calls may be nested safely.
func Batch(fn func()) {
	if fn == nil {
		return
	}
	batchDepth++
	defer func() {
		batchDepth--
		if batchDepth == 0 {
			flushEffects()
		}
	}()
	fn()
}

func flushEffects() {
	for len(pendingEffects) > 0 {
		batch := pendingEffects
		pendingEffects = nil
		for i, e := range batch {
			batch[i] = nil
			if e == nil || e.disposed {
				continue
			}
			e.queued = false
			e.run()
		}
	}
}

// Untrack executes fn without registering Signal/Computed reads on the current observer.
func Untrack[T any](fn func() T) T {
	prev := activeObs
	activeObs = nil
	defer func() { activeObs = prev }()
	return fn()
}

// Scope owns a group of reactive Effects and arbitrary cleanup callbacks, disposing
// them all in LIFO order when Dispose() is called (e.g. on ui.Node unmount).
type Scope struct {
	cleanups []func()
	disposed bool
}

// NewScope creates an empty disposal scope.
func NewScope() *Scope { return &Scope{} }

// Add registers a cleanup callback on s (invoked immediately if s is already disposed).
func (s *Scope) Add(cleanup func()) {
	if cleanup == nil {
		return
	}
	if s.disposed {
		cleanup()
		return
	}
	s.cleanups = append(s.cleanups, cleanup)
}

// Effect creates a reactive Effect bound to s's lifetime.
func (s *Scope) Effect(fn func() func()) {
	if s.disposed {
		return
	}
	s.Add(Effect(fn))
}

// Dispose runs all registered cleanups in reverse registration order and marks s disposed.
func (s *Scope) Dispose() {
	if s == nil || s.disposed {
		return
	}
	s.disposed = true
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		fn := s.cleanups[i]
		s.cleanups[i] = nil
		if fn != nil {
			fn()
		}
	}
	s.cleanups = s.cleanups[:0]
}

// Reset disposes all current cleanups and allows s to collect new bindings (for remount).
func (s *Scope) Reset() {
	if s == nil {
		return
	}
	s.Dispose()
	s.disposed = false
}

// Disposed reports whether Dispose has been called without a subsequent Reset.
func (s *Scope) Disposed() bool { return s != nil && s.disposed }
