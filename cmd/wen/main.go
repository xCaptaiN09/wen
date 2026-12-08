package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/xCaptaiN09/wen/internal/auth"
	"github.com/xCaptaiN09/wen/internal/config"
	"github.com/xCaptaiN09/wen/internal/qwen"
	"github.com/xCaptaiN09/wen/internal/tools"
)

const defaultModel = "qwen3.7-plus"

type toolPermissions string

const (
	permissionApproval toolPermissions = "approval"
	permissionAuto     toolPermissions = "auto"
	permissionFull     toolPermissions = "full"
)

var useColor = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("TERM") != "dumb"
}()

func fg(r, g, b int, s string) string {
	if !useColor {
		return s
	}
	return fmt.Sprintf("\033[38;2;%d;%d;%dm%s\033[0m", r, g, b, s)
}

func fgBold(r, g, b int, s string) string {
	if !useColor {
		return s
	}
	return fmt.Sprintf("\033[1;38;2;%d;%d;%dm%s\033[0m", r, g, b, s)
}

func ansi(code, s string) string {
	if !useColor {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

// Orange & black palette
func orange(s string) string     { return fg(255, 138, 0, s) }
func orangeBold(s string) string { return fgBold(255, 138, 0, s) }
func ember(s string) string      { return fg(235, 92, 20, s) }
func amber(s string) string      { return fg(255, 184, 77, s) }
func cream(s string) string      { return fg(242, 232, 220, s) }
func muted(s string) string      { return fg(132, 120, 110, s) }
func borderC(s string) string    { return fg(82, 58, 38, s) }
func bold(s string) string       { return ansi("1", s) }
func dim(s string) string        { return muted(s) }
func red(s string) string        { return fg(255, 95, 86, s) }
func green(s string) string      { return fg(80, 220, 120, s) }
func yellow(s string) string     { return amber(s) }
func cyan(s string) string       { return orange(s) }

func diffDelLine(s string) string {
	if !useColor {
		return s
	}
	return "\033[48;2;48;18;18;38;2;255;110;100m" + s + "\033[0m"
}

func diffAddLine(s string) string {
	if !useColor {
		return s
	}
	return "\033[48;2;16;44;26;38;2;110;235;140m" + s + "\033[0m"
}

func codeBlockLine(s string, width int) string {
	if !useColor {
		return "  " + s
	}
	pad := width - utf8.RuneCountInString(s) - 2
	if pad < 0 {
		pad = 0
	}
	return "\033[48;2;14;12;11;38;2;238;224;205m " + s + strings.Repeat(" ", pad+1) + "\033[0m"
}

func darkPill(s string) string {
	if !useColor {
		return s
	}
	return "\033[48;2;16;13;11;38;2;255;152;36m " + s + " \033[0m"
}

func termWidth() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w >= 40 {
		if w > 104 {
			return 104
		}
		return w
	}
	return 76
}

func rawTermCols() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w
	}
	return 80
}

type slashCmd struct {
	name string
	desc string
}

var slashCommands = []slashCmd{
	{"/status", "Account, usage, model, effort, and chat info"},
	{"/models", "Switch model with arrow keys"},
	{"/effort", "Set reasoning effort (fast | auto | think)"},
	{"/thinking", "Show or hide thinking text in CLI"},
	{"/undo", "Revert the last file write or edit"},
	{"/compact", "Summarize and move into a fresh context"},
	{"/attach", "Attach an image file for the next turn"},
	{"/clear", "Clear pending image attachments"},
	{"/resume", "Resume a previous chat"},
	{"/ps", "Show shell commands run in this session"},
	{"/new", "Start a fresh chat"},
	{"/auto", "Toggle auto-approve for mutating tools"},
	{"/permissions", "Set tool permissions (approval | auto | full)"},
	{"/help", "Show all commands and shortcuts"},
	{"/exit", "Quit wen and print resume ID"},
}

func clearScreen() {
	if useColor {
		fmt.Print("\033[2J\033[H")
	}
}

func printBanner(cwd, model, effort, chatID string, showThink bool, permissions toolPermissions) {
	w := termWidth()
	inner := w - 2
	if inner < 34 {
		inner = 34
	}

	logoLines := []string{
		"██╗    ██╗███████╗███╗   ██╗",
		"██║    ██║██╔════╝████╗  ██║",
		"██║ █╗ ██║█████╗  ██╔██╗ ██║",
		"██║███╗██║██╔══╝  ██║╚██╗██║",
		"╚███╔███╔╝███████╗██║ ╚████║",
		" ╚══╝╚══╝ ╚══════╝╚═╝  ╚═══╝",
	}
	grad := [][3]int{
		{255, 190, 72},
		{255, 162, 38},
		{255, 138, 0},
		{240, 108, 0},
		{220, 82, 0},
		{196, 62, 0},
	}

	shortID := chatID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	maxDir := inner - 42
	if inner < 76 {
		maxDir = inner - 12
	}
	if maxDir < 20 {
		maxDir = 20
	}
	infoLines := []string{
		orangeBold("WEN CLI") + muted(" · coding agent"),
		muted("dir:    ") + cream(shortPath(cwd, maxDir)),
		muted("model:  ") + amber(model),
		muted("effort: ") + amber(effort) + muted(" · think: ") + onOffStr(showThink) + muted(" · access: ") + amber(string(permissions)),
		muted("chat:   ") + cream(shortID),
		muted("/ cmd · @ file · ! shell · Ctrl+V img"),
	}

	printRow := func(row string, vis int) {
		if vis < inner {
			row += strings.Repeat(" ", inner-vis)
		}
		if useColor {
			fmt.Printf("%s\033[48;2;12;10;9m%s\033[0m%s\n", borderC("│"), row, borderC("│"))
		} else {
			fmt.Printf("│%s│\n", row)
		}
	}

	fmt.Println(borderC("╭" + strings.Repeat("─", inner) + "╮"))
	if inner >= 76 {
		for i, line := range logoLines {
			left := fgBold(grad[i][0], grad[i][1], grad[i][2], line)
			leftVis := utf8.RuneCountInString(line)
			rightVis := visibleLen(infoLines[i])
			gap := inner - 2 - leftVis - rightVis
			if gap < 2 {
				gap = 2
			}
			printRow("  "+left+strings.Repeat(" ", gap)+infoLines[i], 2+leftVis+gap+rightVis)
		}
	} else {
		for i, line := range logoLines {
			left := fgBold(grad[i][0], grad[i][1], grad[i][2], line)
			leftVis := utf8.RuneCountInString(line)
			printRow("  "+left, 2+leftVis)
		}
		fmt.Println(borderC("├" + strings.Repeat("─", inner) + "┤"))
		for _, info := range infoLines {
			printRow("  "+info, 2+visibleLen(info))
		}
	}
	fmt.Println(borderC("╰" + strings.Repeat("─", inner) + "╯"))
}

func shortPath(p string, max int) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(p, home) {
		p = "~" + strings.TrimPrefix(p, home)
	}
	if len(p) <= max {
		return p
	}
	return "..." + p[len(p)-max+3:]
}

func onOffStr(b bool) string {
	if b {
		return orange("on")
	}
	return muted("off")
}

func visibleLen(s string) int {
	n := 0
	inEsc := false
	for _, r := range s {
		if r == '\033' {
			inEsc = true
			continue
		}
		if inEsc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
			continue
		}
		n++
	}
	return n
}

var (
	activeSpinMu sync.Mutex
	activeSpin   *spinner
)

type spinner struct {
	mu     sync.Mutex
	active bool
	stopCh chan struct{}
	doneCh chan struct{}
	label  string
}

func newSpinner(label string) *spinner {
	s := &spinner{
		active: true,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
		label:  label,
	}
	if !useColor {
		close(s.doneCh)
		s.active = false
		return s
	}
	activeSpinMu.Lock()
	activeSpin = s
	activeSpinMu.Unlock()

	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	go func() {
		defer close(s.doneCh)
		i := 0
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for {
			fmt.Fprintf(os.Stderr, "\r\033[2K%s %s", orange(frames[i%len(frames)]), muted(s.label))
			i++
			select {
			case <-s.stopCh:
				fmt.Fprint(os.Stderr, "\r\033[2K")
				return
			case <-t.C:
			}
		}
	}()
	return s
}

func (s *spinner) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.active {
		s.mu.Unlock()
		return
	}
	s.active = false
	close(s.stopCh)
	s.mu.Unlock()
	<-s.doneCh

	activeSpinMu.Lock()
	if activeSpin == s {
		activeSpin = nil
	}
	activeSpinMu.Unlock()
}

// Streaming markdown renderer
type mdRenderer struct {
	atLineStart bool
	inCode      bool
	lineBuf     strings.Builder
	width       int
}

func newMDRenderer() *mdRenderer {
	return &mdRenderer{
		atLineStart: true,
		width:       termWidth(),
	}
}

func (m *mdRenderer) Write(chunk string) {
	for _, r := range chunk {
		if m.inCode {
			if r == '\n' {
				line := m.lineBuf.String()
				m.lineBuf.Reset()
				if strings.HasPrefix(strings.TrimSpace(line), "```") {
					m.inCode = false
					fmt.Println(borderC("  └" + strings.Repeat("─", m.width-5)))
				} else {
					fmt.Println("  " + codeBlockLine(line, m.width-4))
				}
				m.atLineStart = true
				continue
			}
			m.lineBuf.WriteRune(r)
			continue
		}

		if r == '\n' {
			if m.lineBuf.Len() > 0 {
				m.flushLineContent(m.lineBuf.String())
				m.lineBuf.Reset()
			}
			fmt.Print("\n")
			m.atLineStart = true
			continue
		}

		if m.atLineStart {
			m.lineBuf.WriteRune(r)
			s := m.lineBuf.String()
			if strings.HasPrefix(s, "```") {
				continue
			}
			if s == "`" || s == "``" || s == "#" || s == "##" || s == "###" || s == "-" || s == "*" || s == ">" {
				continue
			}
			if strings.HasPrefix(s, "### ") || strings.HasPrefix(s, "## ") || strings.HasPrefix(s, "# ") {
				continue
			}
			if s == "- " || s == "* " {
				fmt.Print(orange("  • "))
				m.lineBuf.Reset()
				m.atLineStart = false
				continue
			}
			if s == "> " {
				fmt.Print(orange("  ▎ "))
				m.lineBuf.Reset()
				m.atLineStart = false
				continue
			}
			m.atLineStart = false
			m.flushInlinePrefix()
			continue
		}

		m.lineBuf.WriteRune(r)
		cur := m.lineBuf.String()
		if !strings.Contains(cur, "`") && !strings.Contains(cur, "**") && !strings.HasSuffix(cur, "*") {
			fmt.Print(cream(cur))
			m.lineBuf.Reset()
		}
	}
}

func (m *mdRenderer) flushInlinePrefix() {
	s := m.lineBuf.String()
	m.lineBuf.Reset()
	fmt.Print(cream(s))
}

func (m *mdRenderer) flushLineContent(line string) {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "```") {
		lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
		if lang == "" {
			lang = "code"
		}
		m.inCode = true
		label := "─ " + lang + " "
		fill := m.width - 4 - utf8.RuneCountInString(label) - 1
		if fill < 2 {
			fill = 2
		}
		fmt.Print("\n  " + borderC("┌") + orangeBold(label) + borderC(strings.Repeat("─", fill)))
		return
	}
	if strings.HasPrefix(line, "### ") {
		fmt.Print(amber(strings.TrimPrefix(line, "### ")))
		return
	}
	if strings.HasPrefix(line, "## ") {
		fmt.Print(orangeBold(strings.TrimPrefix(line, "## ")))
		return
	}
	if strings.HasPrefix(line, "# ") {
		fmt.Print(orangeBold(strings.TrimPrefix(line, "# ")))
		return
	}
	fmt.Print(styleInlineMD(line))
}

func (m *mdRenderer) Flush() {
	if m.lineBuf.Len() > 0 {
		if m.inCode {
			fmt.Print("  " + codeBlockLine(m.lineBuf.String(), m.width-4))
		} else {
			m.flushLineContent(m.lineBuf.String())
		}
		m.lineBuf.Reset()
	}
	if m.inCode {
		fmt.Println("\n" + borderC("  └"+strings.Repeat("─", m.width-5)))
		m.inCode = false
	}
}

func styleInlineMD(s string) string {
	var out strings.Builder
	i := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], "**") {
			if end := strings.Index(s[i+2:], "**"); end != -1 {
				out.WriteString(bold(cream(s[i+2 : i+2+end])))
				i += end + 4
				continue
			}
		}
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end != -1 {
				out.WriteString(amber(s[i+1 : i+1+end]))
				i += end + 2
				continue
			}
		}
		next := strings.IndexAny(s[i+1:], "*`")
		if next == -1 {
			out.WriteString(cream(s[i:]))
			break
		}
		out.WriteString(cream(s[i : i+1+next]))
		i += 1 + next
	}
	return out.String()
}

func enterStreamWatch() func() {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return func() {}
	}
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return func() {}
	}
	orig := *t
	watch := *t
	watch.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	watch.Cc[unix.VMIN] = 1
	watch.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &watch); err != nil {
		return func() {}
	}
	return func() {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, &orig)
	}
}

func watchStreamCancel(ctx context.Context, cancel context.CancelFunc) func() {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var buf [1]byte
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			default:
			}
			if !hasInput(fd, 50) {
				continue
			}
			n, err := os.Stdin.Read(buf[:])
			if err != nil || n == 0 {
				return
			}
			if buf[0] == 3 || buf[0] == 27 {
				if buf[0] == 27 && hasInput(fd, 15) {
					var junk [8]byte
					_, _ = os.Stdin.Read(junk[:])
					continue
				}
				cancel()
				return
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

func hasInput(fd int, timeoutMs int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, timeoutMs)
	return err == nil && n > 0 && (fds[0].Revents&unix.POLLIN) != 0
}

func readKey(fd int) (string, string, error) {
	var buf [4]byte
	n, err := os.Stdin.Read(buf[:1])
	if err != nil || n == 0 {
		return "", "", io.EOF
	}
	b := buf[0]
	switch b {
	case 1:
		return "ctrl-a", "", nil
	case 3:
		return "ctrl-c", "", nil
	case 4:
		return "ctrl-d", "", nil
	case 5:
		return "ctrl-e", "", nil
	case 11:
		return "ctrl-k", "", nil
	case 21:
		return "ctrl-u", "", nil
	case 22:
		return "ctrl-v", "", nil
	case 23:
		return "ctrl-w", "", nil
	case 24:
		return "ctrl-x", "", nil
	case '\r', '\n':
		return "enter", "", nil
	case '\t':
		return "tab", "", nil
	case 127, 8:
		return "backspace", "", nil
	case 27:
		if !hasInput(fd, 25) {
			return "esc", "", nil
		}
		n2, err2 := os.Stdin.Read(buf[1:2])
		if err2 != nil || n2 == 0 {
			return "esc", "", nil
		}
		if buf[1] == '[' && hasInput(fd, 25) {
			var seq strings.Builder
			for i := 0; i < 16; i++ {
				var c [1]byte
				if !hasInput(fd, 20) {
					break
				}
				nr, _ := os.Stdin.Read(c[:])
				if nr == 0 {
					break
				}
				seq.WriteByte(c[0])
				s := seq.String()
				switch s {
				case "A":
					return "up", "", nil
				case "B":
					return "down", "", nil
				case "C":
					return "right", "", nil
				case "D":
					return "left", "", nil
				case "H":
					return "home", "", nil
				case "F":
					return "end", "", nil
				case "3~":
					return "delete", "", nil
				case "200~":
					return "paste-start", "", nil
				}
				if (c[0] >= 'A' && c[0] <= 'Z') || c[0] == '~' {
					break
				}
			}
		}
		return "esc", "", nil
	}
	if b >= 32 && b < 127 {
		return "char", string(b), nil
	}
	if b >= 0xC0 {
		total := 2
		if b >= 0xE0 {
			total = 3
		}
		if b >= 0xF0 {
			total = 4
		}
		for i := 1; i < total; i++ {
			if hasInput(fd, 20) {
				_, _ = os.Stdin.Read(buf[i : i+1])
			}
		}
		r, _ := utf8.DecodeRune(buf[:total])
		if r != utf8.RuneError {
			return "char", string(r), nil
		}
	}
	return "", "", nil
}

func readBracketedPaste(fd int) string {
	var out strings.Builder
	var tail strings.Builder
	for {
		var b [1]byte
		if !hasInput(fd, 150) {
			break
		}
		n, err := os.Stdin.Read(b[:])
		if err != nil || n == 0 {
			break
		}
		tail.WriteByte(b[0])
		ts := tail.String()
		if strings.HasSuffix(ts, "\033[201~") {
			s := ts[:len(ts)-6]
			out.WriteString(s)
			break
		}
		if tail.Len() > 64 {
			keep := ts[len(ts)-6:]
			out.WriteString(ts[:len(ts)-6])
			tail.Reset()
			tail.WriteString(keep)
		}
	}
	if tail.Len() > 0 && !strings.HasSuffix(tail.String(), "\033[201~") {
		out.WriteString(tail.String())
	}
	return out.String()
}

type menuItem struct {
	label string
	value string
}

func selectMenu(title string, items []menuItem, currentIdx int) (string, bool) {
	if len(items) == 0 || !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", false
	}
	fd := int(os.Stdin.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return "", false
	}
	defer term.Restore(fd, oldState)

	idx := currentIdx
	if idx < 0 || idx >= len(items) {
		idx = 0
	}

	render := func(first bool) {
		if !first {
			fmt.Printf("\033[%dA", len(items)+1)
		}
		fmt.Printf("\r\033[2K%s\r\n", orangeBold(title)+" "+muted("(↑/↓ move, Enter select, Esc cancel)"))
		for i, it := range items {
			fmt.Print("\r\033[2K")
			if i == idx {
				fmt.Printf("  %s %s\r\n", orange("›"), bold(amber(it.label)))
			} else {
				fmt.Printf("    %s\r\n", cream(it.label))
			}
		}
	}

	render(true)
	for {
		k, _, rerr := readKey(fd)
		if rerr != nil {
			return "", false
		}
		switch k {
		case "up":
			if idx > 0 {
				idx--
			} else {
				idx = len(items) - 1
			}
			render(false)
		case "down":
			if idx < len(items)-1 {
				idx++
			} else {
				idx = 0
			}
			render(false)
		case "enter":
			return items[idx].value, true
		case "esc", "ctrl-c", "ctrl-d":
			return "", false
		}
	}
}

func filterSlash(prefix string) []slashCmd {
	if !strings.HasPrefix(prefix, "/") || strings.Contains(prefix, " ") {
		return nil
	}
	var out []slashCmd
	for _, c := range slashCommands {
		if strings.HasPrefix(c.name, strings.ToLower(prefix)) {
			out = append(out, c)
		}
	}
	return out
}

func activeAtToken(runes []rune, cursor int) (int, string, bool) {
	if cursor <= 0 || cursor > len(runes) {
		return 0, "", false
	}
	i := cursor - 1
	for i >= 0 {
		r := runes[i]
		if r == ' ' || r == '\t' || r == '\n' {
			return 0, "", false
		}
		if r == '@' {
			if i > 0 && runes[i-1] != ' ' && runes[i-1] != '\t' {
				return 0, "", false
			}
			return i, string(runes[i+1 : cursor]), true
		}
		i--
	}
	return 0, "", false
}

func filterFiles(files []string, query string) []string {
	q := strings.ToLower(query)
	var out []string
	for _, f := range files {
		if q == "" || strings.Contains(strings.ToLower(f), q) {
			out = append(out, f)
			if len(out) >= 8 {
				break
			}
		}
	}
	return out
}

func tryResolveDroppedPath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "'\"")
	if strings.HasPrefix(s, "file://") {
		s = strings.TrimPrefix(s, "file://")
		s = strings.ReplaceAll(s, "%20", " ")
	}
	s = strings.ReplaceAll(s, "\\ ", " ")
	if s == "" || strings.Contains(s, "\n") {
		return "", false
	}
	if !tools.IsImageFile(s) {
		return "", false
	}
	info, err := os.Stat(s)
	if err != nil || info.IsDir() {
		return "", false
	}
	return s, true
}

type imageAttachments struct {
	paths     []string
	clipboard map[string]bool
}

func (a *imageAttachments) removeFrom(index int) {
	for _, path := range a.paths[index:] {
		if a.clipboard[path] {
			_ = os.Remove(path)
			delete(a.clipboard, path)
		}
	}
	a.paths = a.paths[:index]
}

func readClipboardImage() (string, error) {
	if _, err := exec.LookPath("wl-paste"); err != nil {
		return "", fmt.Errorf("wl-paste not installed")
	}
	typesOut, err := exec.Command("wl-paste", "--list-types").Output()
	if err != nil {
		return "", err
	}
	var mime, ext string
	for _, line := range strings.Split(string(typesOut), "\n") {
		t := strings.TrimSpace(line)
		switch t {
		case "image/png":
			mime, ext = t, ".png"
		case "image/jpeg":
			mime, ext = t, ".jpg"
		case "image/webp":
			mime, ext = t, ".webp"
		case "image/gif":
			mime, ext = t, ".gif"
		}
		if mime != "" {
			break
		}
	}
	if mime == "" {
		return "", nil
	}
	data, err := exec.Command("wl-paste", "--type", mime).Output()
	if err != nil || len(data) == 0 {
		return "", fmt.Errorf("failed reading clipboard image")
	}
	tmp, err := os.CreateTemp("", "wen-clip-*"+ext)
	if err != nil {
		return "", err
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

func readClipboardText() string {
	if _, err := exec.LookPath("wl-paste"); err != nil {
		return ""
	}
	out, err := exec.Command("wl-paste", "--no-newline").Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func readPromptLine(stdin *bufio.Reader, cwd string, history []string, attached *imageAttachments) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		line, err := stdin.ReadString('\n')
		return strings.TrimSpace(line), err
	}
	fd := int(os.Stdin.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		line, rerr := stdin.ReadString('\n')
		return strings.TrimSpace(line), rerr
	}
	fmt.Print("\033[?2004h")
	defer func() {
		fmt.Print("\033[?2004l")
		_ = term.Restore(fd, oldState)
	}()

	var runes []rune
	cursor := 0
	histIdx := len(history)
	savedDraft := ""
	sel := 0
	prevRowsBelowStart := 0
	prevCursorRow := 0
	lastCtrlC := false
	statusNotice := ""
	projectFiles := tools.ListProjectFiles(cwd, 300)

	clearPopupAndPrompt := func() {
		if prevCursorRow > 0 {
			fmt.Printf("\033[%dA", prevCursorRow)
		}
		fmt.Print("\r\033[J")
		prevRowsBelowStart = 0
		prevCursorRow = 0
	}

	redraw := func() {
		clearPopupAndPrompt()
		cols := rawTermCols()
		if cols < 20 {
			cols = 80
		}

		text := string(runes)
		promptPrefix := orangeBold("❯ ")
		prefixCols := 2
		fmt.Print(promptPrefix + cream(text))

		totalCols := prefixCols + len(runes)
		endRow := 0
		if totalCols > 0 {
			endRow = (totalCols - 1) / cols
		}

		popupCount := 0
		slashMatches := filterSlash(text)
		atIdx, atQuery, inAt := activeAtToken(runes, cursor)
		_ = atIdx
		var fileMatches []string
		if len(slashMatches) == 0 && inAt {
			fileMatches = filterFiles(projectFiles, atQuery)
		}

		if len(slashMatches) > 0 {
			if sel >= len(slashMatches) {
				sel = 0
			}
			for i, m := range slashMatches {
				fmt.Print("\r\n\033[2K")
				if i == sel {
					fmt.Printf("  %s %-11s %s", orange("›"), orangeBold(m.name), muted(m.desc))
				} else {
					fmt.Printf("    %-11s %s", cream(m.name), muted(m.desc))
				}
			}
			popupCount = len(slashMatches)
		} else if len(fileMatches) > 0 {
			if sel >= len(fileMatches) {
				sel = 0
			}
			for i, f := range fileMatches {
				fmt.Print("\r\n\033[2K")
				if i == sel {
					fmt.Printf("  %s %s", orange("›"), orangeBold("@"+f))
				} else {
					fmt.Printf("    %s", cream("@"+f))
				}
			}
			popupCount = len(fileMatches)
		} else if statusNotice != "" {
			fmt.Printf("\r\n\033[2K  %s", amber(statusNotice))
			popupCount = 1
		} else if len(attached.paths) > 0 {
			names := make([]string, 0, len(attached.paths))
			for i, p := range attached.paths {
				names = append(names, fmt.Sprintf("#%d %s", i+1, filepath.Base(p)))
			}
			fmt.Printf("\r\n\033[2K  %s %s", darkPill("img"), muted(strings.Join(names, ", ")+"  (Ctrl+X to remove)"))
			popupCount = 1
		}

		curCols := prefixCols + cursor
		curRow := curCols / cols
		curCol := curCols % cols

		prevRowsBelowStart = endRow + popupCount
		prevCursorRow = curRow

		up := prevRowsBelowStart - curRow
		if up > 0 {
			fmt.Printf("\033[%dA", up)
		}
		fmt.Printf("\r")
		if curCol > 0 {
			fmt.Printf("\033[%dC", curCol)
		}
	}

	if len(attached.paths) > 0 {
		redraw()
	} else {
		fmt.Print(orangeBold("❯ "))
	}

	insertText := func(s string) {
		s = strings.ReplaceAll(s, "\r\n", " ")
		s = strings.ReplaceAll(s, "\n", " ")
		s = strings.ReplaceAll(s, "\r", "")
		ins := []rune(s)
		tail := append([]rune{}, runes[cursor:]...)
		runes = append(runes[:cursor], append(ins, tail...)...)
		cursor += len(ins)
	}

	for {
		k, ch, rerr := readKey(fd)
		if rerr != nil {
			clearPopupAndPrompt()
			fmt.Print("\r\n")
			return "", rerr
		}
		if k != "ctrl-c" {
			lastCtrlC = false
		}
		statusNotice = ""

		text := string(runes)
		slashMatches := filterSlash(text)
		atIdx, atQuery, inAt := activeAtToken(runes, cursor)
		var fileMatches []string
		if len(slashMatches) == 0 && inAt {
			fileMatches = filterFiles(projectFiles, atQuery)
		}

		switch k {
		case "ctrl-c":
			if len(runes) > 0 {
				runes = nil
				cursor = 0
				sel = 0
				statusNotice = "cleared (press Ctrl+C again to quit)"
				redraw()
				lastCtrlC = true
				continue
			}
			if lastCtrlC {
				clearPopupAndPrompt()
				fmt.Print("\r\n")
				return "/exit", nil
			}
			lastCtrlC = true
			statusNotice = "press Ctrl+C again to exit, or type /exit"
			redraw()

		case "ctrl-d":
			if len(runes) == 0 {
				clearPopupAndPrompt()
				fmt.Print("\r\n")
				return "/exit", io.EOF
			}

		case "paste-start":
			pasted := readBracketedPaste(fd)
			if imgPath, ok := tryResolveDroppedPath(pasted); ok {
				attached.paths = append(attached.paths, imgPath)
				statusNotice = "attached image: " + filepath.Base(imgPath)
			} else if pasted != "" {
				insertText(pasted)
			}
			sel = 0
			redraw()

		case "ctrl-x":
			if last := len(attached.paths) - 1; last >= 0 {
				removed := attached.paths[last]
				attached.removeFrom(last)
				if last > 0 {
					statusNotice = fmt.Sprintf("removed %s (%d left)", filepath.Base(removed), last)
				} else {
					statusNotice = "removed " + filepath.Base(removed)
				}
			} else {
				statusNotice = "no attached images"
			}
			redraw()

		case "ctrl-v":
			imgPath, ierr := readClipboardImage()
			if ierr == nil && imgPath != "" {
				attached.paths = append(attached.paths, imgPath)
				attached.clipboard[imgPath] = true
				statusNotice = "pasted clipboard image: " + filepath.Base(imgPath)
			} else if txt := readClipboardText(); txt != "" {
				if p, ok := tryResolveDroppedPath(txt); ok {
					attached.paths = append(attached.paths, p)
					statusNotice = "attached image: " + filepath.Base(p)
				} else {
					insertText(txt)
				}
			} else {
				statusNotice = "clipboard empty (or no image/text via wl-paste)"
			}
			redraw()

		case "up":
			if len(slashMatches) > 0 {
				if sel > 0 {
					sel--
				} else {
					sel = len(slashMatches) - 1
				}
				redraw()
			} else if len(fileMatches) > 0 {
				if sel > 0 {
					sel--
				} else {
					sel = len(fileMatches) - 1
				}
				redraw()
			} else if len(history) > 0 {
				if histIdx == len(history) {
					savedDraft = string(runes)
				}
				if histIdx > 0 {
					histIdx--
					runes = []rune(history[histIdx])
					cursor = len(runes)
					redraw()
				}
			}

		case "down":
			if len(slashMatches) > 0 {
				if sel < len(slashMatches)-1 {
					sel++
				} else {
					sel = 0
				}
				redraw()
			} else if len(fileMatches) > 0 {
				if sel < len(fileMatches)-1 {
					sel++
				} else {
					sel = 0
				}
				redraw()
			} else if histIdx < len(history) {
				histIdx++
				if histIdx == len(history) {
					runes = []rune(savedDraft)
				} else {
					runes = []rune(history[histIdx])
				}
				cursor = len(runes)
				redraw()
			}

		case "left":
			if cursor > 0 {
				cursor--
				redraw()
			}
		case "right":
			if cursor < len(runes) {
				cursor++
				redraw()
			}
		case "home", "ctrl-a":
			if cursor != 0 {
				cursor = 0
				redraw()
			}
		case "end", "ctrl-e":
			if cursor != len(runes) {
				cursor = len(runes)
				redraw()
			}
		case "ctrl-u":
			if cursor > 0 {
				runes = runes[cursor:]
				cursor = 0
				sel = 0
				redraw()
			}
		case "ctrl-k":
			if cursor < len(runes) {
				runes = runes[:cursor]
				sel = 0
				redraw()
			}
		case "ctrl-w":
			if cursor > 0 {
				i := cursor
				for i > 0 && runes[i-1] == ' ' {
					i--
				}
				for i > 0 && runes[i-1] != ' ' {
					i--
				}
				runes = append(runes[:i], runes[cursor:]...)
				cursor = i
				sel = 0
				redraw()
			}

		case "tab":
			if len(slashMatches) > 0 {
				runes = []rune(slashMatches[sel].name + " ")
				cursor = len(runes)
				sel = 0
				redraw()
			} else if len(fileMatches) > 0 {
				chosen := []rune("@" + fileMatches[sel] + " ")
				tail := append([]rune{}, runes[cursor:]...)
				runes = append(runes[:atIdx], append(chosen, tail...)...)
				cursor = atIdx + len(chosen)
				sel = 0
				redraw()
			}

		case "backspace":
			if cursor > 0 {
				runes = append(runes[:cursor-1], runes[cursor:]...)
				cursor--
				sel = 0
				redraw()
			}
		case "delete":
			if cursor < len(runes) {
				runes = append(runes[:cursor], runes[cursor+1:]...)
				sel = 0
				redraw()
			}

		case "enter":
			final := strings.TrimSpace(string(runes))
			if len(slashMatches) > 0 && final != slashMatches[sel].name {
				final = slashMatches[sel].name
			} else if len(fileMatches) > 0 {
				chosen := []rune("@" + fileMatches[sel] + " ")
				tail := append([]rune{}, runes[cursor:]...)
				runes = append(runes[:atIdx], append(chosen, tail...)...)
				cursor = atIdx + len(chosen)
				sel = 0
				redraw()
				continue
			}
			clearPopupAndPrompt()
			fmt.Printf("%s %s\r\n", orangeBold("❯"), cream(final))
			return final, nil

		case "char":
			r, _ := utf8.DecodeRuneInString(ch)
			tail := append([]rune{}, runes[cursor:]...)
			runes = append(runes[:cursor], append([]rune{r}, tail...)...)
			cursor++
			sel = 0
			redraw()
		}
	}
}

func loadClient() (*config.Session, *qwen.Client) {
	sess, err := config.LoadSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load session: %v (run wen login first)\n", err)
		os.Exit(1)
	}
	c := qwen.NewClient(sess)
	c.OnWAF = func(punishURL string) error {
		activeSpinMu.Lock()
		sp := activeSpin
		activeSpinMu.Unlock()
		if sp != nil {
			sp.Stop()
		}
		fmt.Fprintf(os.Stderr, "\n%s\n", amber("WAF captcha triggered. Opening Chromium to solve..."))
		return auth.SolveCaptcha(punishURL, sess)
	}
	return sess, c
}

func normalizeEffort(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "fast", "off", "false", "0", "none":
		return "fast", true
	case "auto":
		return "auto", true
	case "think", "on", "true", "1":
		return "think", true
	default:
		return "", false
	}
}

func resolveEffort(sess *config.Session, flagMode string) string {
	if flagMode != "" {
		if m, ok := normalizeEffort(flagMode); ok {
			return m
		}
	}
	if sess.ThinkingMode != "" {
		if m, ok := normalizeEffort(sess.ThinkingMode); ok {
			return m
		}
	}
	if sess.Thinking {
		return "think"
	}
	return "fast"
}

func saveThinkState(sess *config.Session, effort string, show bool) {
	sess.ThinkingMode = effort
	sess.Thinking = effort != "fast"
	sess.HideThinking = !show
	_ = config.SaveSession(sess)
}

func renderDiffLines(path string, lines []tools.DiffLine) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "  %s\n", muted("diff "+path))
	limit := 36
	for i, l := range lines {
		if i >= limit {
			fmt.Fprintf(os.Stderr, "  %s\n", muted(fmt.Sprintf("... (%d more diff lines)", len(lines)-limit)))
			break
		}
		switch l.Kind {
		case "@":
			fmt.Fprintf(os.Stderr, "  %s\n", amber("  ···"))
		case "-":
			fmt.Fprintf(os.Stderr, "  %s\n", diffDelLine(fmt.Sprintf("%4d - %s", l.Old, l.Text)))
		case "+":
			fmt.Fprintf(os.Stderr, "  %s\n", diffAddLine(fmt.Sprintf("%4d + %s", l.New, l.Text)))
		default:
			fmt.Fprintf(os.Stderr, "  %s\n", muted(fmt.Sprintf("%4d   %s", l.New, l.Text)))
		}
	}
}

func confirmTool(in *bufio.Reader, permissions *toolPermissions, cwd string, tc qwen.ToolCall) bool {
	if tc.Name == "edit_file" || tc.Name == "write_file" {
		if p, diff := tools.PreviewDiff(cwd, tc.Name, tc.Params); len(diff) > 0 {
			renderDiffLines(p, diff)
		}
	}
	if *permissions != permissionApproval || !tools.IsMutating(tc.Name) {
		return true
	}
	fmt.Fprintf(os.Stderr, "  %s ", amber("Allow? [y/N/a(lways)]:"))
	line, err := in.ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "a", "always":
		*permissions = permissionAuto
		return true
	default:
		return false
	}
}

func confirmExternalRead(in *bufio.Reader, permissions toolPermissions, path string) bool {
	if permissions == permissionFull {
		return true
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	fmt.Fprintf(os.Stderr, "  %s\n  %s ", amber(fmt.Sprintf("Read outside the project: %q", path)), amber("Allow this read? [y/N]:"))
	line, err := in.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return err == nil && (answer == "y" || answer == "yes")
}

func printShellPreview(out string) {
	if out == "" || out == "(no output)" {
		return
	}
	lines := strings.Split(out, "\n")
	limit := 8
	for i := 0; i < len(lines) && i < limit; i++ {
		line := lines[i]
		if len(line) > 120 {
			line = line[:120] + "..."
		}
		fmt.Fprintf(os.Stderr, "     %s\n", muted(line))
	}
	if len(lines) > limit {
		fmt.Fprintf(os.Stderr, "     %s\n", muted(fmt.Sprintf("... (%d more lines)", len(lines)-limit)))
	}
}

func modelTags(m qwen.Model) string {
	var tags []string
	if m.Info.Meta.Capabilities.Thinking {
		if m.Info.Meta.AutoThinking {
			tags = append(tags, "think+auto")
		} else {
			tags = append(tags, "think")
		}
	} else {
		tags = append(tags, "fast-only")
	}
	if m.Info.Meta.Capabilities.Vision {
		tags = append(tags, "vision")
	}
	return strings.Join(tags, ", ")
}

func printStatus(c *qwen.Client, model, effort string, showThink bool, permissions toolPermissions, chatID string, turns int) {
	u, err := c.User()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch user: %v\n", err)
	} else {
		fmt.Printf("%s %s <%s> (%s)\n", muted("User:    "), cream(u.Name), muted(u.Email), u.Role)
	}
	p, err := c.Plan()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch plan: %v\n", err)
	} else {
		fmt.Printf("%s %s (%s)\n", muted("Plan:    "), amber(p.MemberName), p.MemberType)
		fmt.Printf("%s %s remaining (%s)\n", muted("Usage:   "), orange(fmt.Sprintf("%d%%", p.RemainingPercent)), p.Status)
	}
	if model != "" {
		fmt.Printf("%s %s\n", muted("Model:   "), amber(model))
		fmt.Printf("%s %s\n", muted("Effort:  "), effort)
		fmt.Printf("%s %v\n", muted("Thinking:"), showThink)
		fmt.Printf("%s %s\n", muted("Access:  "), permissions)
		fmt.Printf("%s %d turns · %d undo steps\n", muted("Session: "), turns, tools.UndoCount())
	}
	if chatID != "" {
		fmt.Printf("%s %s\n", muted("Chat:    "), chatID)
	}
}

func listModels(c *qwen.Client, current string, interactive bool) (string, []qwen.Model) {
	models, err := c.Models()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch models: %v\n", err)
		return "", nil
	}
	if !interactive {
		for i, m := range models {
			mark := "  "
			if m.ID == current {
				mark = orange("› ")
			}
			fmt.Printf("%2d.%s%-22s %s  %s\n", i+1, mark, m.ID, m.Name, muted("["+modelTags(m)+"]"))
		}
		return "", models
	}
	items := make([]menuItem, 0, len(models))
	curIdx := 0
	for i, m := range models {
		if m.ID == current {
			curIdx = i
		}
		items = append(items, menuItem{
			label: fmt.Sprintf("%-22s %s  %s", m.ID, m.Name, muted("["+modelTags(m)+"]")),
			value: m.ID,
		})
	}
	chosen, ok := selectMenu("Select Model", items, curIdx)
	if !ok {
		return "", models
	}
	return chosen, models
}

func printProcesses() {
	ps := tools.Processes()
	if len(ps) == 0 {
		fmt.Println(muted("No shell commands run in this session."))
		return
	}
	for _, p := range ps {
		dur := p.Duration
		if p.Status == "running" {
			dur = time.Since(p.StartedAt)
		}
		fmt.Printf("#%-2d pid=%-6d %-7s exit=%-2d %-8s %s\n",
			p.ID, p.PID, p.Status, p.ExitCode, dur.Round(time.Millisecond), p.Command)
	}
}

func printHelp() {
	fmt.Println(strings.Join([]string{
		orangeBold("Slash commands:"),
		"  /help, /?                  Show all commands",
		"  /status                    Account, usage, model, effort, and undo info",
		"  /models [id|#]             Switch models (arrow keys if blank, persists)",
		"  /effort [fast|auto|think]  Set reasoning effort (arrow keys if blank, persists)",
		"  /thinking [on|off]         Show or hide thinking text in CLI (persists)",
		"  /undo                      Revert the last edit_file or write_file",
		"  /compact                   Summarize conversation into a fresh chat",
		"  /attach <image>            Attach an image file for your next prompt",
		"  /clear                     Clear attached images",
		"  /resume [id|#]             Resume a previous chat (arrow keys if blank)",
		"  /ps                        Show shell commands run in this session",
		"  /new                       Start a fresh chat",
		"  /auto                      Toggle auto-approve for mutating tools",
		"  /permissions [approval|auto|full]  Set permissions for this session",
		"  /exit, /quit               Quit wen and print resume ID",
		"",
		orangeBold("Shortcuts & input:"),
		"  @file                      Autocomplete and attach project files inline",
		"  !command                   Run shell command directly without model turn",
		"  Ctrl+V                     Paste image from clipboard (wl-paste) or text",
		"  Ctrl+X                     Remove last attached image (keeps typed text)",
		"  Drag & drop                Drop an image file into terminal to attach",
		"  Esc / Ctrl+C (streaming)   Cancel current generation",
		"  Ctrl+C (at prompt)         Clear line (twice to quit)",
	}, "\n"))
}

func printPromptBar(model, effort string, showThink bool, permissions toolPermissions, chatID string, attachedCount int) {
	w := termWidth()
	rule := borderC(strings.Repeat("─", w))
	effortStr := effort
	if effort != "fast" {
		effortStr = amber(effort)
	} else {
		effortStr = muted("fast")
	}
	shortID := chatID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	extra := ""
	if attachedCount > 0 {
		extra = " " + muted("·") + " " + darkPill(fmt.Sprintf("%d img", attachedCount))
	}
	fmt.Printf("\n%s\n%s %s %s %s %s %s %s %s %s%s\n%s\n",
		rule,
		orangeBold(model),
		muted("·"),
		muted("effort:")+" "+effortStr,
		muted("·"),
		muted("think:")+" "+onOffStr(showThink),
		muted("·"),
		muted("access:")+" "+amber(string(permissions)),
		muted("·"),
		muted("chat:"+shortID),
		extra,
		rule,
	)
}

func pickChat(list func(int) ([]qwen.ChatSummary, error), choose func(string, []menuItem, int) (string, bool)) (string, error) {
	const (
		pageSize = 12
		older    = "older"
		newer    = "newer"
	)
	var pages [][]qwen.ChatSummary
	seen := make(map[string]bool)
	serverPage, page := 1, 0
	hasMore := true
	for {
		if page == len(pages) {
			chats, err := list(serverPage)
			if err != nil {
				return "", err
			}
			serverPage++
			var unique []qwen.ChatSummary
			for _, ch := range chats {
				if !seen[ch.ID] {
					seen[ch.ID] = true
					unique = append(unique, ch)
				}
			}
			if len(unique) == 0 {
				if page == 0 {
					return "", fmt.Errorf("no chats found")
				}
				hasMore = false
				page--
				fmt.Println(muted("No older chats."))
				continue
			}
			for len(unique) > 0 {
				end := min(pageSize, len(unique))
				pages = append(pages, unique[:end])
				unique = unique[end:]
			}
		}

		items := make([]menuItem, 0, len(pages[page])+2)
		for _, ch := range pages[page] {
			ts := time.Unix(ch.UpdatedAt, 0).Format("2006-01-02 15:04")
			items = append(items, menuItem{
				label: fmt.Sprintf("%s  %s  %s", muted(fmt.Sprintf("%.8s", ch.ID)), muted(ts), ch.Title),
				value: "chat:" + ch.ID,
			})
		}
		if page > 0 {
			items = append(items, menuItem{label: "Newer chats", value: newer})
		}
		if hasMore || page+1 < len(pages) {
			items = append(items, menuItem{label: "Older chats", value: older})
		}

		chosen, ok := choose(fmt.Sprintf("Resume Chat · Page %d", page+1), items, 0)
		if !ok {
			return "", nil
		}
		switch chosen {
		case older:
			page++
		case newer:
			page--
		default:
			return strings.TrimPrefix(chosen, "chat:"), nil
		}
	}
}

func printThread(detail *qwen.ChatDetail) {
	fmt.Printf("%s %s (%s) [%s]\n", orangeBold("Resuming"), detail.ID, detail.Title, strings.Join(detail.Models, ","))
	for _, m := range detail.Thread {
		if m.Role == "function" || m.Role == "tool" || strings.TrimSpace(m.Content) == "" {
			continue
		}
		fmt.Printf("\n%s\n%s\n", orangeBold("["+m.Role+"]"), cream(m.Content))
	}
}

func loadProjectInstructions(cwd string) string {
	base := fmt.Sprintf("You are wen, a concise terminal coding agent running in %s. Use the wen local tools to inspect, edit, and run commands rather than guessing.", cwd)
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return base
	}
	defer root.Close()
	for _, name := range []string{"AGENTS.md", "WEN.md"} {
		data, err := root.ReadFile(name)
		if err == nil && len(data) > 0 {
			content := string(data)
			if len(content) > 8000 {
				content = content[:8000]
			}
			return base + "\n\nProject instructions from " + name + ":\n" + content
		}
	}
	return base
}

func expandAtMentions(cwd, prompt string, attached *[]string) string {
	fields := strings.Fields(prompt)
	var extra strings.Builder
	seen := make(map[string]bool)
	for _, tok := range fields {
		if !strings.HasPrefix(tok, "@") || len(tok) < 2 {
			continue
		}
		rel := strings.TrimRight(tok[1:], ".,;:!?)\"'")
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		full := filepath.Clean(filepath.Join(cwd, rel))
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			continue
		}
		if tools.IsImageFile(full) {
			*attached = append(*attached, full)
			continue
		}
		if info.Size() > 128*1024 {
			continue
		}
		data, rerr := os.ReadFile(full)
		if rerr != nil {
			continue
		}
		fmt.Fprintf(&extra, "\n\n<file path=%q>\n%s\n</file>", rel, string(data))
	}
	if extra.Len() == 0 {
		return prompt
	}
	return prompt + extra.String()
}

func runChatLoop(c *qwen.Client, sess *config.Session, model, chatID, parentID, initialPrompt string, autoApprove bool, effort string, showThink, oneShot bool, resumeDetail *qwen.ChatDetail) error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	permissions := permissionApproval
	if autoApprove {
		permissions = permissionAuto
	}
	if !oneShot {
		clearScreen()
		printBanner(cwd, model, effort, chatID, showThink, permissions)
		if resumeDetail != nil {
			fmt.Println()
			printThread(resumeDetail)
		}
		defer func() {
			if chatID != "" {
				fmt.Printf("\n%s %s\n%s %s\n", muted("Session:"), cream(chatID), muted("Resume: "), orange("wen resume "+chatID))
			}
		}()
	}

	opts := qwen.StreamOpts{
		Instructions:   loadProjectInstructions(cwd),
		LocalMCP:       tools.Registry(),
		ThinkingMode:   effort,
		ThinkingFormat: "summary",
	}
	stdin := bufio.NewReader(os.Stdin)
	approveExternal := func(path string) bool {
		return confirmExternalRead(stdin, permissions, path)
	}
	var history []string
	attached := imageAttachments{clipboard: make(map[string]bool)}
	defer attached.removeFrom(0)
	turns := 0

	send := func(prompt string) error {
		expanded := expandAtMentions(cwd, prompt, &attached.paths)
		var uploaded []qwen.UploadedFile
		if len(attached.paths) > 0 {
			sp := newSpinner(fmt.Sprintf("uploading %d image(s)...", len(attached.paths)))
			for _, imgPath := range attached.paths {
				uf, uerr := c.UploadImage(context.Background(), imgPath)
				if uerr != nil {
					sp.Stop()
					attached.removeFrom(0)
					return fmt.Errorf("image upload (%s): %w", filepath.Base(imgPath), uerr)
				}
				uploaded = append(uploaded, *uf)
			}
			sp.Stop()
			attached.removeFrom(0)
		}

		opts.ThinkingMode = effort
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		streamOnce := func(fn func(onDelta func(phase, text string)) (qwen.StreamResult, error)) (qwen.StreamResult, error) {
			hasText := false
			inThink := false
			md := newMDRenderer()
			sp := newSpinner("thinking...")
			firstDelta := true

			closeThink := func() {
				if inThink {
					if useColor {
						fmt.Print("\033[0m")
					}
					fmt.Print("\n\n")
					inThink = false
				}
			}

			onDelta := func(phase, text string) {
				if firstDelta {
					sp.Stop()
					firstDelta = false
				}
				if phase == "think" {
					if !showThink {
						return
					}
					if !inThink {
						if hasText {
							md.Flush()
							fmt.Println()
							hasText = false
						}
						fmt.Printf("%s\n", ember("thinking"))
						if useColor {
							fmt.Print("\033[38;2;140;126;112m")
						}
						inThink = true
					}
					fmt.Print(text)
					return
				}
				closeThink()
				hasText = true
				md.Write(text)
			}

			restoreWatch := enterStreamWatch()
			stopCancelWatch := watchStreamCancel(ctx, cancel)
			res, serr := fn(onDelta)
			stopCancelWatch()
			restoreWatch()
			sp.Stop()
			closeThink()
			md.Flush()
			if hasText {
				fmt.Println()
			}
			return res, serr
		}

		res, err := streamOnce(func(onDelta func(phase, text string)) (qwen.StreamResult, error) {
			return c.StreamTurnCtx(ctx, chatID, parentID, model, expanded, uploaded, opts, onDelta)
		})
		if err != nil {
			if ctx.Err() == context.Canceled {
				fmt.Fprintf(os.Stderr, "%s\n", amber("interrupted"))
				return nil
			}
			return err
		}
		if res.ResponseID != "" {
			parentID = res.ResponseID
		}

		for len(res.ToolCalls) > 0 {
			results := make(map[string][]map[string]string)
			for _, tc := range res.ToolCalls {
				fmt.Fprintf(os.Stderr, "%s %s %s\n", orange("•"), orangeBold(tc.Name), cream(tools.FormatCall(tc.Name, tc.Params)))
				var out string
				var failed bool
				if confirmTool(stdin, &permissions, cwd, tc) {
					t0 := time.Now()
					sp := newSpinner("running " + tc.Name + "...")
					out, failed = tools.Execute(cwd, tc.Name, tc.Params, approveExternal)
					sp.Stop()
					elapsed := time.Since(t0).Round(time.Millisecond)
					if failed {
						fmt.Fprintf(os.Stderr, "  %s %s\n", red("└─ error"), muted("("+elapsed.String()+")"))
					} else {
						fmt.Fprintf(os.Stderr, "  %s %s\n", green("└─ ok"), muted("("+elapsed.String()+")"))
					}
					if tc.Name == "run_shell" {
						printShellPreview(out)
					}
				} else {
					out = "Tool call failed: User denied permission"
					fmt.Fprintf(os.Stderr, "  %s\n", amber("└─ denied"))
				}
				srv := tc.Server
				if srv == "" {
					srv = "wen"
				}
				results[srv] = append(results[srv], map[string]string{tc.Name: out})
			}

			res, err = streamOnce(func(onDelta func(phase, text string)) (qwen.StreamResult, error) {
				return c.StreamToolResultsCtx(ctx, chatID, parentID, model, results, opts, onDelta)
			})
			if err != nil {
				if ctx.Err() == context.Canceled {
					fmt.Fprintf(os.Stderr, "%s\n", amber("interrupted"))
					return nil
				}
				return err
			}
			if res.ResponseID != "" {
				parentID = res.ResponseID
			}
		}
		turns++
		return nil
	}

	if initialPrompt != "" {
		if err := send(initialPrompt); err != nil {
			return err
		}
		if oneShot {
			return nil
		}
	}

	var cachedModels []qwen.Model
	for {
		printPromptBar(model, effort, showThink, permissions, chatID, len(attached.paths))
		trimmed, err := readPromptLine(stdin, cwd, history, &attached)
		if err != nil && err != io.EOF {
			return err
		}
		if trimmed == "" {
			if err == io.EOF {
				break
			}
			continue
		}

		if p, ok := tryResolveDroppedPath(trimmed); ok {
			attached.paths = append(attached.paths, p)
			fmt.Printf("%s %s\n", orange("attached image:"), filepath.Base(p))
			continue
		}

		if strings.HasPrefix(trimmed, "!") {
			shellCmd := strings.TrimSpace(strings.TrimPrefix(trimmed, "!"))
			if shellCmd != "" {
				history = append(history, trimmed)
				out, failed := tools.RunShellCommand(cwd, shellCmd)
				if failed {
					fmt.Fprintln(os.Stderr, red(out))
				} else {
					fmt.Println(cream(out))
				}
			}
			continue
		}

		if strings.HasPrefix(trimmed, "/") {
			fields := strings.Fields(trimmed)
			cmd := strings.ToLower(fields[0])
			arg := ""
			if len(fields) > 1 {
				arg = strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
			}

			switch cmd {
			case "/exit", "/quit":
				return nil
			case "/help", "/?":
				printHelp()
			case "/status":
				printStatus(c, model, effort, showThink, permissions, chatID, turns)
			case "/ps":
				printProcesses()
			case "/auto":
				if permissions == permissionApproval {
					permissions = permissionAuto
				} else {
					permissions = permissionApproval
				}
				fmt.Printf("auto-approve: %v\n", permissions == permissionAuto)
			case "/permissions":
				if arg == "" && term.IsTerminal(int(os.Stdin.Fd())) {
					items := []menuItem{
						{label: "Approval · ask for writes, shell commands, and external reads", value: string(permissionApproval)},
						{label: "Auto · preapprove writes and shell commands", value: string(permissionAuto)},
						{label: "Full · preapprove all tools, including external reads", value: string(permissionFull)},
					}
					current := 0
					for i, item := range items {
						if item.value == string(permissions) {
							current = i
							break
						}
					}
					var ok bool
					arg, ok = selectMenu("Tool Permissions", items, current)
					if !ok {
						break
					}
				}
				if arg != "" {
					switch next := toolPermissions(strings.ToLower(arg)); next {
					case permissionApproval, permissionAuto, permissionFull:
						permissions = next
					default:
						fmt.Fprintln(os.Stderr, "Use /permissions [approval|auto|full]")
					}
				}
				fmt.Printf("Tool permissions: %s\n", permissions)
			case "/undo":
				msg, uerr := tools.UndoLast()
				if uerr != nil {
					fmt.Fprintf(os.Stderr, "%s\n", red(uerr.Error()))
				} else {
					fmt.Printf("%s %s\n", green("undone:"), msg)
				}
			case "/attach":
				if arg == "" {
					fmt.Println("Usage: /attach <path-to-image>")
					break
				}
				p := strings.Trim(arg, "'\"")
				p = strings.TrimPrefix(p, "file://")
				if !filepath.IsAbs(p) {
					p = filepath.Join(cwd, p)
				}
				if _, serr := os.Stat(p); serr != nil {
					fmt.Fprintf(os.Stderr, "%s\n", red(serr.Error()))
					break
				}
				attached.paths = append(attached.paths, p)
				fmt.Printf("%s %s\n", orange("attached:"), filepath.Base(p))
			case "/clear":
				attached.removeFrom(0)
				fmt.Println(muted("cleared pending image attachments"))
			case "/compact":
				sp := newSpinner("compacting session...")
				var summary strings.Builder
				compactOpts := opts
				compactOpts.ThinkingMode = effort
				compactOpts.LocalMCP = nil
				_, serr := c.StreamTurn(chatID, parentID, model, "Summarize our conversation so far concisely: key decisions, files edited, current state, and next steps.", compactOpts, func(phase, text string) {
					if phase != "think" {
						summary.WriteString(text)
					}
				})
				sp.Stop()
				if serr != nil {
					fmt.Fprintf(os.Stderr, "%s\n", red("compact failed: "+serr.Error()))
					break
				}
				if strings.TrimSpace(summary.String()) == "" {
					fmt.Fprintln(os.Stderr, red("compact failed: empty summary"))
					break
				}
				newCID, cerr := c.CreateChat(model)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "%s\n", red("create chat failed: "+cerr.Error()))
					break
				}
				seedRes, seedErr := c.StreamTurn(newCID, "", model, "Previous session summary for context:\n\n"+summary.String()+"\n\nAcknowledge briefly with 'Ready.'", compactOpts, nil)
				if seedErr != nil {
					fmt.Fprintf(os.Stderr, "%s\n", red("compact failed: "+seedErr.Error()))
					break
				}
				if seedRes.ResponseID == "" {
					fmt.Fprintln(os.Stderr, red("compact failed: missing summary response ID"))
					break
				}
				chatID, parentID, turns = newCID, seedRes.ResponseID, 0
				fmt.Printf("%s %.8s\n", green("compacted into new chat:"), chatID)
			case "/thinking", "/think":
				switch strings.ToLower(arg) {
				case "on", "true", "1", "show":
					showThink = true
				case "off", "false", "0", "hide":
					showThink = false
				case "":
					showThink = !showThink
				default:
					fmt.Println("Invalid option. Use: /thinking [on|off]")
					continue
				}
				saveThinkState(sess, effort, showThink)
				fmt.Printf("thinking: %v\n", showThink)
			case "/effort":
				if arg == "" {
					efforts := []menuItem{
						{"fast   — direct response, no reasoning", "fast"},
						{"auto   — model decides when to reason", "auto"},
						{"think  — always reason before answering", "think"},
					}
					curIdx := 0
					for i, it := range efforts {
						if it.value == effort {
							curIdx = i
						}
					}
					chosen, ok := selectMenu("Reasoning Effort", efforts, curIdx)
					if !ok {
						break
					}
					arg = chosen
				}
				if m, ok := normalizeEffort(arg); ok {
					effort = m
					saveThinkState(sess, effort, showThink)
					fmt.Printf("effort: %s\n", effort)
				} else {
					fmt.Println("Invalid effort. Use: fast, auto, or think.")
				}
			case "/models", "/model":
				if arg == "" {
					chosen, models := listModels(c, model, true)
					if len(models) > 0 {
						cachedModels = models
					}
					arg = chosen
				}
				if idx, perr := strconv.Atoi(arg); perr == nil {
					if len(cachedModels) == 0 {
						models, merr := c.Models()
						if merr != nil {
							fmt.Fprintf(os.Stderr, "fetch models: %v\n", merr)
							break
						}
						cachedModels = models
					}
					if idx < 1 || idx > len(cachedModels) {
						fmt.Fprintf(os.Stderr, "model number %d is out of range\n", idx)
						break
					}
					arg = cachedModels[idx-1].ID
				}
				if arg == "" || arg == model {
					break
				}
				cid, cerr := c.CreateChat(arg)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "switch model: %v\n", cerr)
					break
				}
				model, chatID, parentID, turns = arg, cid, "", 0
				sess.SelectedModel = model
				if err := config.SaveSession(sess); err != nil {
					fmt.Fprintf(os.Stderr, "save default model: %v\n", err)
				}
				fmt.Printf("model switched to %s\n", amber(model))
			case "/new":
				cid, cerr := c.CreateChat(model)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "create chat: %v\n", cerr)
				} else {
					chatID = cid
					parentID = ""
					turns = 0
					fmt.Printf("New chat: %s (model: %s)\n", chatID, amber(model))
				}
			case "/resume":
				targetID := arg
				if targetID == "" {
					picked, perr := pickChat(c.ListChats, selectMenu)
					if perr != nil {
						fmt.Fprintf(os.Stderr, "list chats: %v\n", perr)
						break
					}
					targetID = picked
					if targetID == "" {
						break
					}
				} else if idx, perr := strconv.Atoi(targetID); perr == nil && idx >= 1 {
					if chats, lerr := c.ListChats(1); lerr == nil && idx <= len(chats) {
						targetID = chats[idx-1].ID
					}
				}
				detail, gerr := c.GetChat(targetID)
				if gerr != nil {
					fmt.Fprintf(os.Stderr, "load chat: %v\n", gerr)
					break
				}
				chatID = detail.ID
				parentID = detail.LeafID
				if len(detail.Models) > 0 && detail.Models[0] != "" {
					model = detail.Models[0]
				}
				turns = 0
				printThread(detail)
			default:
				fmt.Printf("Unknown command: %s (try /help)\n", cmd)
			}
			if err == io.EOF {
				break
			}
			continue
		}

		history = append(history, trimmed)
		if serr := send(trimmed); serr != nil {
			fmt.Fprintf(os.Stderr, "%s\n", red("error: "+serr.Error()))
		}
		if err == io.EOF {
			break
		}
	}
	return nil
}

type chatFlags struct {
	model        string
	auto         bool
	effort       string
	hideThinking bool
	setShowThink bool
	oneShot      bool
	prompt       string
	rest         []string
}

func parseChatArgs(args []string) chatFlags {
	var f chatFlags
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-y" || arg == "--yes":
			f.auto = true
		case arg == "-t" || arg == "--think" || arg == "--thinking":
			f.effort = "think"
		case arg == "--effort":
			if i+1 < len(args) {
				i++
				if m, ok := normalizeEffort(args[i]); ok {
					f.effort = m
				}
			}
		case strings.HasPrefix(arg, "--effort="):
			parts := strings.SplitN(arg, "=", 2)
			if m, ok := normalizeEffort(parts[1]); ok {
				f.effort = m
			}
		case arg == "--auto-think":
			f.effort = "auto"
		case arg == "--fast" || arg == "--no-think":
			f.effort = "fast"
		case arg == "--hide-thinking":
			f.setShowThink = true
			f.hideThinking = true
		case arg == "--show-thinking":
			f.setShowThink = true
			f.hideThinking = false
		case arg == "-p" || arg == "--prompt":
			f.oneShot = true
			if i+1 < len(args) {
				i++
				f.prompt = args[i]
			}
		case arg == "-m" || arg == "--model":
			if i+1 < len(args) {
				i++
				f.model = args[i]
			}
		default:
			f.rest = append(f.rest, arg)
		}
	}
	return f
}

func resolveShowThink(sess *config.Session, f chatFlags) bool {
	if f.setShowThink {
		return !f.hideThinking
	}
	return !sess.HideThinking
}

func runChatCmd(args []string) {
	sess, c := loadClient()
	f := parseChatArgs(args)
	model := f.model
	if model == "" {
		model = sess.SelectedModel
	}
	if model == "" {
		model = defaultModel
	}
	effort := resolveEffort(sess, f.effort)
	showThink := resolveShowThink(sess, f)
	prompt := f.prompt
	if prompt == "" && len(f.rest) > 0 {
		prompt = strings.Join(f.rest, " ")
	}
	if f.oneShot && prompt == "" {
		fmt.Fprintln(os.Stderr, "-p requires a prompt")
		os.Exit(1)
	}
	cid, err := c.CreateChat(model)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create chat: %v\n", err)
		os.Exit(1)
	}
	if err := runChatLoop(c, sess, model, cid, "", prompt, f.auto, effort, showThink, f.oneShot, nil); err != nil {
		fmt.Fprintf(os.Stderr, "chat error: %v\n", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) < 2 || (strings.HasPrefix(os.Args[1], "-") && os.Args[1] != "-h" && os.Args[1] != "--help") {
		runChatCmd(os.Args[1:])
		return
	}

	switch os.Args[1] {
	case "login":
		sess, err := auth.Login()
		if err != nil {
			fmt.Fprintf(os.Stderr, "login error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Logged in. Token length: %d, Cookies: %d\n", len(sess.Token), len(sess.Cookies))

	case "status":
		sess, c := loadClient()
		m := sess.SelectedModel
		if m == "" {
			m = defaultModel
		}
		printStatus(c, m, resolveEffort(sess, ""), !sess.HideThinking, permissionApproval, "", 0)

	case "models":
		sess, c := loadClient()
		cur := sess.SelectedModel
		if cur == "" {
			cur = defaultModel
		}
		listModels(c, cur, false)

	case "model":
		sess, _ := loadClient()
		if len(os.Args) < 3 {
			cur := sess.SelectedModel
			if cur == "" {
				cur = defaultModel
			}
			fmt.Println(cur)
			return
		}
		sess.SelectedModel = os.Args[2]
		if err := config.SaveSession(sess); err != nil {
			fmt.Fprintf(os.Stderr, "save session: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Default model set to %s\n", sess.SelectedModel)

	case "chats":
		_, c := loadClient()
		chats, err := c.ListChats(1)
		if err != nil {
			fmt.Fprintf(os.Stderr, "list chats: %v\n", err)
			os.Exit(1)
		}
		for _, ch := range chats {
			ts := time.Unix(ch.UpdatedAt, 0).Format("2006-01-02 15:04")
			fmt.Printf("%s  %s  %s\n", ch.ID, ts, ch.Title)
		}

	case "chat":
		runChatCmd(os.Args[2:])

	case "resume":
		f := parseChatArgs(os.Args[2:])
		sess, c := loadClient()
		var chatID string
		if len(f.rest) > 0 {
			chatID = f.rest[0]
		} else {
			var err error
			chatID, err = pickChat(c.ListChats, selectMenu)
			if err != nil {
				fmt.Fprintf(os.Stderr, "list chats: %v\n", err)
				os.Exit(1)
			}
			if chatID == "" {
				return
			}
		}
		detail, err := c.GetChat(chatID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "load chat: %v\n", err)
			os.Exit(1)
		}
		model := f.model
		if model == "" && len(detail.Models) > 0 && detail.Models[0] != "" {
			model = detail.Models[0]
		}
		if model == "" {
			model = sess.SelectedModel
		}
		if model == "" {
			model = defaultModel
		}
		effort := resolveEffort(sess, f.effort)
		showThink := resolveShowThink(sess, f)
		if err := runChatLoop(c, sess, model, detail.ID, detail.LeafID, f.prompt, f.auto, effort, showThink, f.oneShot, detail); err != nil {
			fmt.Fprintf(os.Stderr, "chat error: %v\n", err)
			os.Exit(1)
		}

	case "probe":
		if len(os.Args) < 3 {
			fmt.Println("Usage: wen probe <path>")
			os.Exit(1)
		}
		_, c := loadClient()
		code, body, err := c.GetRaw(os.Args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "probe error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("HTTP %d\n%s\n", code, string(body))

	case "help", "-h", "--help":
		printHelp()

	default:
		fmt.Printf("Unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}
