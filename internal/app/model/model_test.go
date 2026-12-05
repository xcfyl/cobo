package model

import "testing"

type readCountingCredentials struct{ reads int }

func (c *readCountingCredentials) Get(string) (string, error) { c.reads++; return "secret", nil }
func (c *readCountingCredentials) Set(string, string) error   { return nil }

func TestCredentialReadIsCachedPerReference(t *testing.T) {
	store := &readCountingCredentials{}
	service := &Service{credentials: store}
	for range 3 {
		value, err := service.Credential("one")
		if err != nil || value != "secret" {
			t.Fatalf("credential = %q, %v", value, err)
		}
	}
	if store.reads != 1 {
		t.Fatalf("reads = %d, want 1", store.reads)
	}
	if _, err := service.Credential("two"); err != nil {
		t.Fatal(err)
	}
	if store.reads != 2 {
		t.Fatalf("reads = %d, want 2", store.reads)
	}
}
