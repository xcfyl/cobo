package term

import (
	"bytes"
	"io"
	"sync"
)

// MemoryTerminal is a deterministic, in-memory Backend for unit tests and golden frames.
type MemoryTerminal struct {
	mu       sync.Mutex
	size     Size
	caps     Capabilities
	entered  bool
	restored bool
	mouseOn  bool
	out      bytes.Buffer
	inCh     chan []byte
	pending  []byte
	resizeCh chan Size
	closed   bool
}

// NewMemory creates a headless MemoryTerminal with the requested dimensions and caps.
func NewMemory(cols, rows int, caps Capabilities) *MemoryTerminal {
	return &MemoryTerminal{
		size:     Size{Cols: cols, Rows: rows},
		caps:     caps,
		inCh:     make(chan []byte, 64),
		resizeCh: make(chan Size, 8),
	}
}

func (m *MemoryTerminal) Enter(opts Options) (Capabilities, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entered = true
	m.mouseOn = opts.Mouse
	return m.caps, nil
}

func (m *MemoryTerminal) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restored = true
	m.entered = false
	return nil
}

func (m *MemoryTerminal) Size() (Size, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.size, nil
}

func (m *MemoryTerminal) Capabilities() Capabilities {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.caps
}

func (m *MemoryTerminal) ResizeCh() <-chan Size { return m.resizeCh }

func (m *MemoryTerminal) SetMouse(enabled bool, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mouseOn = enabled
	return nil
}

// PushInput injects raw terminal input bytes (keys, mouse packets, paste).
func (m *MemoryTerminal) PushInput(data []byte) {
	cp := append([]byte(nil), data...)
	m.inCh <- cp
}

// SetSize updates the simulated terminal dimensions and emits a resize notification.
func (m *MemoryTerminal) SetSize(cols, rows int) {
	m.mu.Lock()
	m.size = Size{Cols: cols, Rows: rows}
	m.mu.Unlock()
	m.resizeCh <- Size{Cols: cols, Rows: rows}
}

func (m *MemoryTerminal) Read(p []byte) (int, error) {
	m.mu.Lock()
	if len(m.pending) > 0 {
		n := copy(p, m.pending)
		m.pending = m.pending[n:]
		m.mu.Unlock()
		return n, nil
	}
	m.mu.Unlock()
	chunk, ok := <-m.inCh
	if !ok {
		return 0, io.EOF
	}
	n := copy(p, chunk)
	if n < len(chunk) {
		m.mu.Lock()
		m.pending = append(m.pending, chunk[n:]...)
		m.mu.Unlock()
	}
	return n, nil
}

func (m *MemoryTerminal) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.out.Write(p)
}

func (m *MemoryTerminal) Close() error {
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.inCh)
	}
	m.mu.Unlock()
	return m.Restore()
}

// Written returns all bytes emitted to the simulated terminal so far.
func (m *MemoryTerminal) Written() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.out.Bytes()...)
}

// ResetWritten clears captured output bytes.
func (m *MemoryTerminal) ResetWritten() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.out.Reset()
}

// Restored reports whether Restore was called.
func (m *MemoryTerminal) Restored() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.restored
}
