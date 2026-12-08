package tools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileToolsAndUndo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	for _, step := range []struct{ name, params, want string }{
		{"write_file", `{"path":"note.txt","content":"line 1\nline 2\n"}`, "wrote"},
		{"read_file", `{"path":"note.txt","offset":2,"limit":1}`, "line 2"},
		{"list_dir", `{"path":"."}`, "note.txt"},
		{"search_files", `{"path":".","pattern":"line 2"}`, "line 2"},
		{"edit_file", `{"path":"note.txt","old_string":"line 2","new_string":"updated"}`, "edited"},
		{"read_file", `{"path":"note.txt"}`, "updated"},
	} {
		out, failed := Execute(dir, step.name, json.RawMessage(step.params), nil)
		if failed || !strings.Contains(out, step.want) {
			t.Fatalf("%s = %q (failed %v), want %q", step.name, out, failed, step.want)
		}
	}
	if _, err := UndoLast(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "line 1\nline 2\n" {
		t.Fatalf("undo edit = %q, %v", data, err)
	}
	if _, err := UndoLast(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("undo creation: stat = %v", err)
	}
}

func TestShellProcessRecord(t *testing.T) {
	out, failed := RunShellCommand(t.TempDir(), "printf fixture")
	if failed || out != "fixture" {
		t.Fatalf("shell returned %q (failed %v)", out, failed)
	}
	procs := Processes()
	last := procs[len(procs)-1]
	if last.Status != "done" || last.PID == 0 {
		t.Fatalf("unexpected process record %+v", last)
	}
}

func TestUndoRetainsEntryAfterRestoreFailure(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "notes")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "draft.txt")
	if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, failed := Execute(dir, "write_file", json.RawMessage(`{"path":"notes/draft.txt","content":"after"}`), nil); failed {
		t.Fatal(out)
	}
	if err := os.Rename(folder, folder+".moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoLast(); err == nil {
		t.Fatal("undo unexpectedly succeeded with the parent missing")
	}
	if err := os.Rename(folder+".moved", folder); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoLast(); err != nil {
		t.Fatalf("undo could not be retried: %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "before" {
		t.Fatalf("restored file = %q, %v", data, err)
	}
}

func TestFileToolsAskBeforeReadingOutsideProject(t *testing.T) {
	project := t.TempDir()
	other := t.TempDir()
	note := filepath.Join(other, "shared.txt")
	if err := os.WriteFile(note, []byte("sample text"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, path, want string
	}{
		{"read_file", note, "sample text"},
		{"list_dir", other, "shared.txt"},
		{"search_files", other, "sample text"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params, err := json.Marshal(map[string]string{"path": tt.path, "pattern": "sample text"})
			if err != nil {
				t.Fatal(err)
			}
			requests := 0
			for _, allow := range []bool{false, true} {
				out, failed := Execute(project, tt.name, params, func(path string) bool {
					requests++
					if path != tt.path {
						t.Fatalf("approval requested for %q, want %q", path, tt.path)
					}
					return allow
				})
				if allow && (failed || !strings.Contains(out, tt.want)) {
					t.Fatalf("approved tool = %q, failed = %t", out, failed)
				}
				if !allow && (!failed || !strings.Contains(out, "requires approval")) {
					t.Fatalf("denied tool = %q, failed = %t", out, failed)
				}
			}
			if requests != 2 {
				t.Fatalf("approval requests = %d, want 2", requests)
			}
		})
	}
}

func TestFileToolsScopeSymlinks(t *testing.T) {
	project := t.TempDir()
	other := t.TempDir()
	for name, content := range map[string]string{
		filepath.Join(project, "local.txt"): "local fixture",
		filepath.Join(other, "shared.txt"):  "external fixture",
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(other, "shared.txt"), filepath.Join(project, "shared.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("local.txt", filepath.Join(project, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	out, failed := Execute(project, "read_file", json.RawMessage(`{"path":"alias.txt"}`), nil)
	if failed || out != "local fixture" {
		t.Fatalf("local alias = %q, failed = %t", out, failed)
	}
	out, failed = Execute(project, "read_file", json.RawMessage(`{"path":"shared.txt"}`), nil)
	if !failed || !strings.Contains(out, "requires approval") {
		t.Fatalf("external alias = %q, failed = %t", out, failed)
	}
	out, failed = Execute(project, "search_files", json.RawMessage(`{"pattern":"fixture"}`), nil)
	if failed || !strings.Contains(out, "local fixture") || strings.Contains(out, "external fixture") {
		t.Fatalf("search = %q, failed = %t", out, failed)
	}
}
