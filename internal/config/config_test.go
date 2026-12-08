package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveSessionReplacesOldPermissions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := SessionPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old session"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := Session{Token: "test-token", SelectedModel: "test-model"}
	if err := SaveSession(&want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSession()
	if err != nil {
		t.Fatal(err)
	}
	if got.Token != want.Token || got.SelectedModel != want.SelectedModel {
		t.Fatal("session did not round-trip")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("session permissions = %o, want 600", info.Mode().Perm())
	}
}
