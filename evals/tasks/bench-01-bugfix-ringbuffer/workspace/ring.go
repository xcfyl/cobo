package ring

type Buffer[T any] struct {
	buf   []T
	head  int
	count int
}

func New[T any](capacity int) *Buffer[T] {
	return &Buffer[T]{buf: make([]T, capacity)}
}

func (r *Buffer[T]) Push(v T) {
	if r.count == len(r.buf) {
		r.buf[r.head] = v
		r.head = (r.head + 1) % len(r.buf)
		return
	}
	idx := (r.head + r.count) % len(r.buf)
	r.buf[idx] = v
	r.count++
}

func (r *Buffer[T]) Items() []T {
	out := make([]T, r.count)
	for i := 0; i < r.count; i++ {
		out[i] = r.buf[(r.head+i+1)%len(r.buf)]
	}
	return out
}
