package semver

import (
	"reflect"
	"testing"
)

func TestSortVersions(t *testing.T) {
	in := []string{"1.10.0", "1.2.0", "1.2.0-alpha.1", "1.2.0-beta.1", "0.9.5"}
	want := []string{"0.9.5", "1.2.0-alpha.1", "1.2.0-beta.1", "1.2.0", "1.10.0"}
	if got := SortVersions(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
