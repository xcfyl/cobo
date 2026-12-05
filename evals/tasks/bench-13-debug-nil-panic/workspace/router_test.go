package router

import "testing"

func TestDispatchNilAndHeaders(t *testing.T) {
	if got := Dispatch(nil); got != "400" {
		t.Fatalf("Dispatch(nil) = %q, want 400", got)
	}
	if got := Dispatch(&Request{Path: "/health"}); got != "200" {
		t.Fatalf("Dispatch(/health) = %q, want 200", got)
	}
	if got := Dispatch(&Request{Path: "/secret"}); got != "401" {
		t.Fatalf("Dispatch(/secret) = %q, want 401", got)
	}
	if got := Dispatch(&Request{Path: "/secret", Headers: map[string]string{"Authorization": "Bearer ok"}}); got != "200:/secret" {
		t.Fatalf("Dispatch(auth) = %q", got)
	}
}
