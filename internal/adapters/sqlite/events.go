package sqlite

// WatchEvents subscribes to changes for a session or subagent. Each wakeup means
// the consumer should read again from its own cursor, so a slow subscriber only
// needs one queued signal. Stop removes the subscription and may be called twice.
func (s *Store) WatchEvents(streamID string) (updates <-chan struct{}, stop func()) {
	wake := make(chan struct{}, 1)
	s.eventsMu.Lock()
	if s.eventWatchers == nil {
		s.eventWatchers = make(map[string]map[chan struct{}]struct{})
	}
	if s.eventWatchers[streamID] == nil {
		s.eventWatchers[streamID] = make(map[chan struct{}]struct{})
	}
	s.eventWatchers[streamID][wake] = struct{}{}
	s.eventsMu.Unlock()
	return wake, func() {
		s.eventsMu.Lock()
		watchers := s.eventWatchers[streamID]
		delete(watchers, wake)
		if len(watchers) == 0 {
			delete(s.eventWatchers, streamID)
		}
		s.eventsMu.Unlock()
	}
}

// NotifyEvents wakes subscribers after a commit or an in-memory progress change.
func (s *Store) NotifyEvents(streamID string) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	for wake := range s.eventWatchers[streamID] {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
