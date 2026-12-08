package acct

import "testing"

func TestLoadAccount(t *testing.T) {
	if got := LoadAccount("42"); got != "acct:42" {
		t.Fatalf("got %q", got)
	}
	if got := HandleProfile("7"); got != "profile=acct:7" {
		t.Fatalf("got %q", got)
	}
	if got := HandleAudit("7"); got != "audit=acct:7" {
		t.Fatalf("got %q", got)
	}
	b := FetchUserBatch([]string{"1", "2"})
	if len(b) != 2 || b[0] != "acct:1" || b[1] != "acct:2" {
		t.Fatalf("batch %v", b)
	}
}
