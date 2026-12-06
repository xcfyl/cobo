package input

import "time"

// Keymap resolves single keys and two-key <leader> chords (e.g. "ctrl+x" then "b").
type Keymap struct {
	leader        string
	leaderTimeout time.Duration
	direct        map[string]string
	chords        map[string]string

	armed   bool
	armedAt time.Time
}

// NewKeymap constructs a Keymap with an optional leader key (e.g. "ctrl+x").
func NewKeymap(leader string, timeout time.Duration) *Keymap {
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	return &Keymap{
		leader:        leader,
		leaderTimeout: timeout,
		direct:        make(map[string]string, 16),
		chords:        make(map[string]string, 16),
	}
}

// Bind registers a direct key binding (e.g. "ctrl+p" -> "palette").
func (km *Keymap) Bind(key, action string) {
	km.direct[key] = action
}

// BindChord registers a second key after <leader> (e.g. "b" -> "toggle_sidebar").
func (km *Keymap) BindChord(key, action string) {
	km.chords[key] = action
}

// LeaderArmed reports whether the keymap is currently waiting for a chord follow-up.
func (km *Keymap) LeaderArmed(now time.Time) bool {
	if !km.armed {
		return false
	}
	if now.Sub(km.armedAt) > km.leaderTimeout {
		km.armed = false
		return false
	}
	return true
}

// CancelLeader clears any pending leader state.
func (km *Keymap) CancelLeader() {
	km.armed = false
}

// Match evaluates ev against direct and leader-chord bindings.
// consumed is true when the key armed the leader or resolved/cancelled a chord.
func (km *Keymap) Match(ev KeyEvent, now time.Time) (action string, consumed bool) {
	name := ev.String()
	if km.LeaderArmed(now) {
		km.armed = false
		if act, ok := km.chords[name]; ok {
			return act, true
		}
		if ev.Code == KeyEscape {
			return "", true
		}
		return "", false
	}
	if km.leader != "" && name == km.leader {
		km.armed = true
		km.armedAt = now
		return "", true
	}
	if act, ok := km.direct[name]; ok {
		return act, true
	}
	return "", false
}
