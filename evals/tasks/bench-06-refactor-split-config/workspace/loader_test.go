package cfg

import (
	"os"
	"testing"
)

func TestLoadDefaultsAndValidateFile(t *testing.T) {
	if _, err := os.Stat("validate.go"); err != nil {
		t.Fatalf("expected validate.go to exist: %v", err)
	}
	c, err := Load([]byte("{}"))
	if err != nil || c.Host != "127.0.0.1" || c.Port != 8080 {
		t.Fatalf("defaults = %+v (%v)", c, err)
	}
	if _, err := Load([]byte(`{"port":70000}`)); err == nil {
		t.Fatal("expected error for port 70000")
	}
	c2 := Config{Host: " localhost ", Port: 9000}
	if err := c2.Normalize(); err != nil || c2.Host != "localhost" {
		t.Fatalf("Normalize = %+v (%v)", c2, err)
	}
}
