package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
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

type undoEntry struct {
	Path        string
	Existed     bool
	PrevContent []byte
}

var (
	procMu     sync.Mutex
	procs      []ProcessInfo
	nextProcID int

	undoMu    sync.Mutex
	undoStack []undoEntry
)

func Processes() []ProcessInfo {
	procMu.Lock()
	defer procMu.Unlock()
	out := make([]ProcessInfo, len(procs))
	copy(out, procs)
	return out
}

func UndoCount() int {
	undoMu.Lock()
	defer undoMu.Unlock()
	return len(undoStack)
}

func pushUndo(path string, existed bool, prev []byte) {
	undoMu.Lock()
	defer undoMu.Unlock()
	cp := make([]byte, len(prev))
	copy(cp, prev)
	undoStack = append(undoStack, undoEntry{
		Path:        path,
		Existed:     existed,
		PrevContent: cp,
	})
}

func UndoLast() (string, error) {
	undoMu.Lock()
	defer undoMu.Unlock()
	if len(undoStack) == 0 {
		return "", fmt.Errorf("nothing to undo")
	}
	index := len(undoStack) - 1
	entry := undoStack[index]

	message := "reverted "
	if entry.Existed {
		if err := os.WriteFile(entry.Path, entry.PrevContent, 0o644); err != nil {
			return "", err
		}
	} else {
		if err := os.Remove(entry.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		message = "removed created file "
	}
	undoStack[index] = undoEntry{}
	undoStack = undoStack[:index]
	return message + entry.Path, nil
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

func IsImageFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		return true
	default:
		return false
	}
}

func ListProjectFiles(cwd string, max int) []string {
	if max <= 0 {
		max = 300
	}
	var files []string
	_ = filepath.WalkDir(cwd, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "dist" || name == "build" || name == "target" || name == ".venv" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(cwd, path)
		if rerr != nil || rel == "." {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= max {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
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

type DiffLine struct {
	Kind string // " ", "-", "+"
	Old  int
	New  int
	Text string
}

func computeDiff(oldText, newText string) []DiffLine {
	a := strings.Split(oldText, "\n")
	b := strings.Split(newText, "\n")
	if len(a) > 600 || len(b) > 600 {
		var out []DiffLine
		for i, l := range a {
			if i >= 40 {
				break
			}
			out = append(out, DiffLine{Kind: "-", Old: i + 1, Text: l})
		}
		for i, l := range b {
			if i >= 40 {
				break
			}
			out = append(out, DiffLine{Kind: "+", New: i + 1, Text: l})
		}
		return out
	}

	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var raw []DiffLine
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			raw = append(raw, DiffLine{Kind: " ", Old: i + 1, New: j + 1, Text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			raw = append(raw, DiffLine{Kind: "-", Old: i + 1, Text: a[i]})
			i++
		} else {
			raw = append(raw, DiffLine{Kind: "+", New: j + 1, Text: b[j]})
			j++
		}
	}
	for i < m {
		raw = append(raw, DiffLine{Kind: "-", Old: i + 1, Text: a[i]})
		i++
	}
	for j < n {
		raw = append(raw, DiffLine{Kind: "+", New: j + 1, Text: b[j]})
		j++
	}

	keep := make([]bool, len(raw))
	const ctxLines = 2
	for idx, l := range raw {
		if l.Kind != " " {
			start := idx - ctxLines
			if start < 0 {
				start = 0
			}
			end := idx + ctxLines
			if end >= len(raw) {
				end = len(raw) - 1
			}
			for k := start; k <= end; k++ {
				keep[k] = true
			}
		}
	}

	var filtered []DiffLine
	lastKept := -1
	for idx, l := range raw {
		if !keep[idx] {
			continue
		}
		if lastKept != -1 && idx > lastKept+1 {
			filtered = append(filtered, DiffLine{Kind: "@", Text: "..."})
		}
		filtered = append(filtered, l)
		lastKept = idx
	}
	return filtered
}

func PreviewDiff(cwd, name string, rawParams json.RawMessage) (string, []DiffLine) {
	switch name {
	case "edit_file":
		var p struct {
			Path      string `json:"path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if json.Unmarshal(rawParams, &p) != nil || p.OldString == "" {
			return "", nil
		}
		target := resolvePath(cwd, p.Path)
		data, err := os.ReadFile(target)
		if err != nil {
			return "", nil
		}
		src := string(data)
		if strings.Count(src, p.OldString) != 1 {
			return "", nil
		}
		updated := strings.Replace(src, p.OldString, p.NewString, 1)
		return p.Path, computeDiff(src, updated)

	case "write_file":
		var p struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if json.Unmarshal(rawParams, &p) != nil {
			return "", nil
		}
		target := resolvePath(cwd, p.Path)
		oldData, err := os.ReadFile(target)
		if err == nil {
			return p.Path, computeDiff(string(oldData), p.Content)
		}
		lines := strings.Split(p.Content, "\n")
		var out []DiffLine
		for i, l := range lines {
			out = append(out, DiffLine{Kind: "+", New: i + 1, Text: l})
		}
		return p.Path, out
	}
	return "", nil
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

func openReadScope(cwd, path string, approveExternal func(string) bool) (*os.Root, string, error) {
	project, err := filepath.Abs(cwd)
	if err != nil {
		return nil, "", err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return nil, "", err
	}
	target, err := filepath.EvalSymlinks(resolvePath(project, path))
	if err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(project, target)
	if err != nil {
		return nil, "", err
	}
	if filepath.IsLocal(rel) {
		root, err := os.OpenRoot(project)
		return root, filepath.ToSlash(rel), err
	}

	if approveExternal == nil || !approveExternal(target) {
		return nil, "", fmt.Errorf("read outside the project requires approval")
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		root, err := os.OpenRoot(target)
		return root, ".", err
	}
	root, err := os.OpenRoot(filepath.Dir(target))
	return root, filepath.Base(target), err
}

func truncate(s string) string {
	if len(s) <= maxOutputBytes {
		return s
	}
	return s[:maxOutputBytes] + fmt.Sprintf("\n... [truncated %d bytes]", len(s)-maxOutputBytes)
}

func RunShellCommand(cwd, command string) (string, bool) {
	recID := startProcessRecord(command)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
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
}

func Execute(cwd, name string, rawParams json.RawMessage, approveExternal func(string) bool) (string, bool) {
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
		root, rel, err := openReadScope(cwd, p.Path, approveExternal)
		if err != nil {
			return "error: " + err.Error(), true
		}
		defer root.Close()
		data, err := root.ReadFile(rel)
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
			if p.Limit > 0 && p.Limit < end-start {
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
		prev, rerr := os.ReadFile(target)
		existed := rerr == nil
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "error: " + err.Error(), true
		}
		if err := os.WriteFile(target, []byte(p.Content), 0o644); err != nil {
			return "error: " + err.Error(), true
		}
		pushUndo(target, existed, prev)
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
		pushUndo(target, true, data)
		return "edited " + p.Path, false

	case "list_dir":
		var p struct {
			Path string `json:"path"`
		}
		if len(rawParams) > 0 {
			if err := json.Unmarshal(rawParams, &p); err != nil {
				return "error: invalid params: " + err.Error(), true
			}
		}
		root, start, err := openReadScope(cwd, p.Path, approveExternal)
		if err != nil {
			return "error: " + err.Error(), true
		}
		defer root.Close()
		var out []string
		err = fs.WalkDir(root.FS(), start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == start {
					return err
				}
				return nil
			}
			rel, _ := filepath.Rel(start, path)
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
					return fs.SkipDir
				}
			} else {
				out = append(out, rel)
			}
			if len(out) >= 200 {
				return fs.SkipAll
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
		root, start, err := openReadScope(cwd, p.Path, approveExternal)
		if err != nil {
			return "error: " + err.Error(), true
		}
		defer root.Close()
		var matches []string
		walkErr := fs.WalkDir(root.FS(), start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == start {
					return err
				}
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil || info.Size() > 1024*1024 {
				return nil
			}
			data, rerr := root.ReadFile(path)
			if rerr != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			full := filepath.Join(root.Name(), filepath.FromSlash(path))
			rel, _ := filepath.Rel(cwd, full)
			if !filepath.IsLocal(rel) {
				rel = full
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
						return fs.SkipAll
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
		return RunShellCommand(cwd, p.Command)

	default:
		return "error: unknown tool " + name, true
	}
}
