package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxOutputBytes = 16 * 1024

type Spec struct {
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

func Registry() map[string]any {
	return map[string]any{
		"wen": map[string]Spec{
			"read_file": {
				Description: "Read a text file by path. Supports optional 1-based line offset and line limit.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":   map[string]any{"type": "string", "description": "File path"},
						"offset": map[string]any{"type": "integer", "description": "1-based start line"},
						"limit":  map[string]any{"type": "integer", "description": "Max lines to return"},
					},
					"required": []string{"path"},
				},
			},
			"write_file": {
				Description: "Create or overwrite a file with the given content.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "File path"},
						"content": map[string]any{"type": "string", "description": "Full file contents"},
					},
					"required": []string{"path", "content"},
				},
			},
			"edit_file": {
				Description: "Replace an exact unique string in an existing file.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string", "description": "File path"},
						"old_string": map[string]any{"type": "string", "description": "Exact existing text to replace"},
						"new_string": map[string]any{"type": "string", "description": "Replacement text"},
					},
					"required": []string{"path", "old_string", "new_string"},
				},
			},
			"list_dir": {
				Description: "List files and directories under a path (up to 2 levels deep).",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "Directory path, defaults to ."},
					},
				},
			},
			"run_shell": {
				Description: "Execute a bash shell command in the working directory (30s timeout).",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "Shell command to run"},
					},
					"required": []string{"command"},
				},
			},
		},
	}
}

func IsMutating(name string) bool {
	switch name {
	case "write_file", "edit_file", "run_shell":
		return true
	default:
		return false
	}
}

func resolvePath(cwd, p string) string {
	if p == "" {
		return cwd
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(cwd, p))
}

func truncate(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}
	return s[:maxOutputBytes] + fmt.Sprintf("\n... [truncated %d bytes]", len(s)-maxOutputBytes)
}

func Execute(cwd, name string, rawParams json.RawMessage) string {
	switch name {
	case "read_file":
		var p struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error()
		}
		data, err := os.ReadFile(resolvePath(cwd, p.Path))
		if err != nil {
			return "error: " + err.Error()
		}
		text := string(data)
		if p.Offset > 0 || p.Limit > 0 {
			lines := strings.Split(text, "\n")
			start := 0
			if p.Offset > 1 {
				start = p.Offset - 1
			}
			if start >= len(lines) {
				return ""
			}
			end := len(lines)
			if p.Limit > 0 && start+p.Limit < end {
				end = start + p.Limit
			}
			text = strings.Join(lines[start:end], "\n")
		}
		return truncate(text)

	case "write_file":
		var p struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error()
		}
		target := resolvePath(cwd, p.Path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "error: " + err.Error()
		}
		if err := os.WriteFile(target, []byte(p.Content), 0o644); err != nil {
			return "error: " + err.Error()
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(p.Content), p.Path)

	case "edit_file":
		var p struct {
			Path      string `json:"path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error()
		}
		if p.OldString == "" {
			return "error: old_string cannot be empty"
		}
		target := resolvePath(cwd, p.Path)
		data, err := os.ReadFile(target)
		if err != nil {
			return "error: " + err.Error()
		}
		src := string(data)
		n := strings.Count(src, p.OldString)
		if n == 0 {
			return "error: old_string not found"
		}
		if n > 1 {
			return fmt.Sprintf("error: old_string matched %d times; include more context", n)
		}
		updated := strings.Replace(src, p.OldString, p.NewString, 1)
		if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
			return "error: " + err.Error()
		}
		return "edited " + p.Path

	case "list_dir":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(rawParams, &p)
		root := resolvePath(cwd, p.Path)
		var out []string
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			if rel == "." {
				return nil
			}
			if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			depth := strings.Count(rel, string(filepath.Separator))
			if d.IsDir() {
				out = append(out, rel+"/")
				if depth >= 1 {
					return filepath.SkipDir
				}
			} else {
				out = append(out, rel)
			}
			if len(out) >= 200 {
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			return "error: " + err.Error()
		}
		return strings.Join(out, "\n")

	case "run_shell":
		var p struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", p.Command)
		cmd.Dir = cwd
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		err := cmd.Run()
		out := strings.TrimSpace(buf.String())
		if ctx.Err() == context.DeadlineExceeded {
			return truncate(out + "\nerror: command timed out after 30s")
		}
		if err != nil {
			if out == "" {
				return "error: " + err.Error()
			}
			return truncate(out + "\nexit: " + err.Error())
		}
		if out == "" {
			return "(no output)"
		}
		return truncate(out)

	default:
		return "error: unknown tool " + name
	}
}
