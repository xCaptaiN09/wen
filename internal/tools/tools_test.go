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
		out, failed := Execute(dir, step.name, json.RawMessage(step.params))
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
