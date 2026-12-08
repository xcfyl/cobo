package metrics

import "testing"

func TestAverage(t *testing.T) {
	if got := Average(nil); got != 0 {
		t.Fatalf("Average(nil) = %d, want 0", got)
	}
	if got := Average([]int{10, 20, 30}); got != 20 {
		t.Fatalf("Average = %d, want 20", got)
	}
}
