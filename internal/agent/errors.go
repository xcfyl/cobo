package agent

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrBudget           = errors.New("model context budget exhausted")
	ErrTurns            = errors.New("turn limit reached")
	ErrOutputLimit      = errors.New("model hit its output limit")
	ErrNothingToCompact = errors.New("no new history to compact")
	ErrCostLimit        = errors.New("cost budget limit reached")
	ErrDoomLoop         = errors.New("repeated tool call loop detected")
	// ErrShutdown may be passed as a context cancel cause when the daemon is
	// stopping. The loop aborts in-flight work without marking pending or
	// interrupted calls terminal so the next startup can resume cleanly.
	ErrShutdown = errors.New("backend shutting down")
)

type ErrorKind string

const (
	ErrAuth            ErrorKind = "auth"
	ErrNotFound        ErrorKind = "not_found"
	ErrRateLimit       ErrorKind = "rate_limit"
	ErrUnavailable     ErrorKind = "unavailable"
	ErrTimeout         ErrorKind = "timeout"
	ErrContextOverflow ErrorKind = "context_overflow"
	ErrProtocol        ErrorKind = "protocol"
)

// ModelError is a classified provider failure. Adapters return it so that the
// loop can decide on retries and compaction without knowing the protocol.
type ModelError struct {
	Kind       ErrorKind
	Status     int // HTTP status, 0 when unknown
	Detail     string
	RetryAfter time.Duration
}

func (e *ModelError) Error() string {
	label := map[ErrorKind]string{
		ErrAuth:            "provider authentication or access denied",
		ErrNotFound:        "model or endpoint not found",
		ErrRateLimit:       "provider rate limit reached",
		ErrUnavailable:     "provider temporarily unavailable",
		ErrTimeout:         "provider request timed out",
		ErrContextOverflow: "provider context limit reached",
		ErrProtocol:        "provider rejected request",
	}[e.Kind]
	if label == "" {
		label = string(e.Kind)
	}
	if e.Status != 0 {
		label = fmt.Sprintf("%s (HTTP %d)", label, e.Status)
	}
	if e.Detail != "" {
		label += ": " + e.Detail
	}
	return label
}

func (e *ModelError) retryable() bool {
	return e.Kind == ErrRateLimit || e.Kind == ErrUnavailable || e.Kind == ErrTimeout
}
