package svc

import "testing"

func TestFinalDiscount(t *testing.T) {
	if got := FinalDiscount(1000, 15); got != 850 {
		t.Fatalf("FinalDiscount(1000, 15) = %d, want 850", got)
	}
	if got := FinalDiscount(500, 0); got != 500 {
		t.Fatalf("FinalDiscount(500, 0) = %d, want 500", got)
	}
	if got := FinalDiscount(500, 100); got != 0 {
		t.Fatalf("FinalDiscount(500, 100) = %d, want 0", got)
	}
}
