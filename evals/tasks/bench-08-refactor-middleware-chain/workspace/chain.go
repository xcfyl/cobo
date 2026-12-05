package mw

type Handler func(log *[]string)
type Middleware func(Handler) Handler

func Chain(h Handler, mws ...Middleware) Handler {
	for _, mw := range mws {
		h = mw(h)
	}
	return h
}
