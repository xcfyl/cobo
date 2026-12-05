package ring

import (
	"reflect"
	"testing"
)

func TestBufferWrapAround(t *testing.T) {
	b := New[int](3)
	b.Push(1)
	b.Push(2)
	if got := b.Items(); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("partial items = %v, want [1 2]", got)
	}
	b.Push(3)
	b.Push(4)
	b.Push(5)
	if got := b.Items(); !reflect.DeepEqual(got, []int{3, 4, 5}) {
		t.Fatalf("wrapped items = %v, want [3 4 5]", got)
	}
}
