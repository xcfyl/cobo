package mw

import (
	"reflect"
	"testing"
)

func wrap(name string) Middleware {
	return func(next Handler) Handler {
		return func(log *[]string) {
			*log = append(*log, "before:"+name)
			next(log)
			*log = append(*log, "after:"+name)
		}
	}
}

func TestChainOrder(t *testing.T) {
	var log []string
	h := Chain(func(l *[]string) { *l = append(*l, "core") }, wrap("auth"), wrap("trace"))
	h(&log)
	want := []string{"before:auth", "before:trace", "core", "after:trace", "after:auth"}
	if !reflect.DeepEqual(log, want) {
		t.Fatalf("got %v, want %v", log, want)
	}
}
