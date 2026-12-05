package kv

import (
	"errors"
	"testing"
)

func TestTypedErrors(t *testing.T) {
	svc := NewService(NewStore())
	if _, err := svc.Lookup("  "); err == nil {
		t.Fatal("expected validation error")
	} else {
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "key" {
			t.Fatalf("expected *ValidationError{Field:key}, got %T %v", err, err)
		}
	}
	if _, err := svc.Lookup("absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) || nf.Key != "absent" {
			t.Fatalf("expected *NotFoundError{Key:absent}, got %T %v", err, err)
		}
	}
}
