package credentials

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("missing"); err == nil {
		t.Fatal("missing credential must fail")
	}
	if err := store.Set("ref", "secret"); err != nil {
		t.Fatal(err)
	}
	value, err := store.Get("ref")
	if err != nil || value != "secret" {
		t.Fatalf("Get = %q, %v", value, err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err = reopened.Get("ref")
	if err != nil || value != "secret" {
		t.Fatalf("reopened Get = %q, %v", value, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("permissions = %o, want 600", mode)
		}
	}
}

func TestFileStoreTightensPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions are not available on windows")
	}
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"secrets":{}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("permissions = %o, want 600", mode)
	}
}

func TestFileStoreRejectsUnknownFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"version":99,"secrets":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("unsupported version must fail")
	}
}
