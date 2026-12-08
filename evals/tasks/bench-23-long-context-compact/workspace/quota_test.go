package quota

import "testing"

func TestCheck(t *testing.T) {
	if err := Check(5, 10); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	err := Check(10, 10)
	if err == nil || err.Error() != "ERR_QUOTA_EXCEEDED_429" {
		t.Fatalf("Check(10,10) = %v, want ERR_QUOTA_EXCEEDED_429", err)
	}
}
