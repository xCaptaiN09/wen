package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const maxOutputBytes = 16 * 1024

type Spec struct {
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type ProcessInfo struct {
	ID        int
	PID       int
	Command   string
	Status    string
	ExitCode  int
	StartedAt time.Time
	Duration  time.Duration
}

var (
	procMu     sync.Mutex
	procs      []ProcessInfo
	nextProcID int
)

func Processes() []ProcessInfo {
	procMu.Lock()
	defer procMu.Unlock()
	out := make([]ProcessInfo, len(procs))
	copy(out, procs)
	return out
}

func startProcessRecord(command string) int {
	procMu.Lock()
	defer procMu.Unlock()
	nextProcID++
	procs = append(procs, ProcessInfo{
		ID:        nextProcID,
		Command:   command,
		Status:    "running",
		StartedAt: time.Now(),
	})
	return nextProcID
}

func setProcessPID(id, pid int) {
	procMu.Lock()
	defer procMu.Unlock()
	for i := range procs {
		if procs[i].ID == id {
			procs[i].PID = pid
			return
		}
	}
}

func finishProcessRecord(id int, status string, exitCode int) {
	procMu.Lock()
	defer procMu.Unlock()
	for i := range procs {
		if procs[i].ID == id {
			procs[i].Status = status
			procs[i].ExitCode = exitCode
			procs[i].Duration = time.Since(procs[i].StartedAt)
			return
		}
	}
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
			"search_files": {
				Description: "Search text or regex across files in a directory. Returns matching path:line:text entries.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{"type": "string", "description": "Regex or substring pattern to search for"},
						"path":    map[string]any{"type": "string", "description": "Directory or file path, defaults to ."},
					},
					"required": []string{"pattern"},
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

func FormatCall(name string, rawParams json.RawMessage) string {
	switch name {
	case "run_shell":
		var p struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Command != "" {
			return "$ " + p.Command
		}
	case "read_file":
		var p struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Path != "" {
			if p.Offset > 0 || p.Limit > 0 {
				return fmt.Sprintf("%s (offset=%d limit=%d)", p.Path, p.Offset, p.Limit)
			}
			return p.Path
		}
	case "write_file", "edit_file":
		var p struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Path != "" {
			return p.Path
		}
	case "list_dir":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(rawParams, &p)
		if p.Path == "" {
			return "."
		}
		return p.Path
	case "search_files":
		var p struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if json.Unmarshal(rawParams, &p) == nil && p.Pattern != "" {
			if p.Path == "" {
				p.Path = "."
			}
			return fmt.Sprintf("%q in %s", p.Pattern, p.Path)
		}
	}
	return strings.TrimSpace(string(rawParams))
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

func Execute(cwd, name string, rawParams json.RawMessage) (string, bool) {
	switch name {
	case "read_file":
		var p struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error(), true
		}
		data, err := os.ReadFile(resolvePath(cwd, p.Path))
		if err != nil {
			return "error: " + err.Error(), true
		}
		text := string(data)
		if p.Offset > 0 || p.Limit > 0 {
			lines := strings.Split(text, "\n")
			start := 0
			if p.Offset > 1 {
				start = p.Offset - 1
			}
			if start >= len(lines) {
				return "", false
			}
			end := len(lines)
			if p.Limit > 0 && start+p.Limit < end {
				end = start + p.Limit
			}
			text = strings.Join(lines[start:end], "\n")
		}
		return truncate(text), false

	case "write_file":
		var p struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error(), true
		}
		target := resolvePath(cwd, p.Path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "error: " + err.Error(), true
		}
		if err := os.WriteFile(target, []byte(p.Content), 0o644); err != nil {
			return "error: " + err.Error(), true
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(p.Content), p.Path), false

	case "edit_file":
		var p struct {
			Path      string `json:"path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error(), true
		}
		if p.OldString == "" {
			return "error: old_string cannot be empty", true
		}
		target := resolvePath(cwd, p.Path)
		data, err := os.ReadFile(target)
		if err != nil {
			return "error: " + err.Error(), true
		}
		src := string(data)
		n := strings.Count(src, p.OldString)
		if n == 0 {
			return "error: old_string not found", true
		}
		if n > 1 {
			return fmt.Sprintf("error: old_string matched %d times; include more context", n), true
		}
		updated := strings.Replace(src, p.OldString, p.NewString, 1)
		if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
			return "error: " + err.Error(), true
		}
		return "edited " + p.Path, false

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
			return "error: " + err.Error(), true
		}
		return strings.Join(out, "\n"), false

	case "search_files":
		var p struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error(), true
		}
		if p.Pattern == "" {
			return "error: pattern is required", true
		}
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			re = regexp.MustCompile(regexp.QuoteMeta(p.Pattern))
		}
		root := resolvePath(cwd, p.Path)
		var matches []string
		walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil || info.Size() > 1024*1024 {
				return nil
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			rel, _ := filepath.Rel(cwd, path)
			if rel == "" || strings.HasPrefix(rel, "..") {
				rel = path
			}
			sc := bufio.NewScanner(bytes.NewReader(data))
			sc.Buffer(make([]byte, 16*1024), 256*1024)
			lineNo := 0
			for sc.Scan() {
				lineNo++
				line := sc.Text()
				if re.MatchString(line) {
					if len(line) > 200 {
						line = line[:200] + "..."
					}
					matches = append(matches, fmt.Sprintf("%s:%d:%s", rel, lineNo, line))
					if len(matches) >= 120 {
						return filepath.SkipAll
					}
				}
			}
			return nil
		})
		if walkErr != nil {
			return "error: " + walkErr.Error(), true
		}
		if len(matches) == 0 {
			return "(no matches)", false
		}
		return truncate(strings.Join(matches, "\n")), false

	case "run_shell":
		var p struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return "error: invalid params: " + err.Error(), true
		}
		recID := startProcessRecord(p.Command)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "bash", "-c", p.Command)
		cmd.Dir = cwd
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		if err := cmd.Start(); err != nil {
			finishProcessRecord(recID, "error", -1)
			return "error: " + err.Error(), true
		}
		if cmd.Process != nil {
			setProcessPID(recID, cmd.Process.Pid)
		}
		err := cmd.Wait()
		out := strings.TrimSpace(buf.String())
		if ctx.Err() == context.DeadlineExceeded {
			finishProcessRecord(recID, "timeout", -1)
			return truncate(out + "\nerror: command timed out after 30s"), true
		}
		if err != nil {
			code := 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			}
			finishProcessRecord(recID, "error", code)
			if out == "" {
				return "error: " + err.Error(), true
			}
			return truncate(out + "\nexit: " + err.Error()), true
		}
		finishProcessRecord(recID, "done", 0)
		if out == "" {
			return "(no output)", false
		}
		return truncate(out), false

	default:
		return "error: unknown tool " + name, true
	}
}
