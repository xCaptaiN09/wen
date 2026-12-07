package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/xCaptaiN09/wen/internal/auth"
	"github.com/xCaptaiN09/wen/internal/config"
	"github.com/xCaptaiN09/wen/internal/qwen"
	"github.com/xCaptaiN09/wen/internal/tools"
)

const defaultModel = "qwen3.7-plus"

var useColor = func() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode()&os.ModeCharDevice) != 0 && os.Getenv("TERM") != "dumb"
}()

func ansi(code, s string) string {
	if !useColor {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func dim(s string) string    { return ansi("2", s) }
func bold(s string) string   { return ansi("1", s) }
func red(s string) string    { return ansi("31", s) }
func green(s string) string  { return ansi("32", s) }
func yellow(s string) string { return ansi("33", s) }
func cyan(s string) string   { return ansi("36", s) }

func termWidth() int {
	cmd := exec.Command("stty", "size")
	if tty, err := os.Open("/dev/tty"); err == nil {
		defer tty.Close()
		cmd.Stdin = tty
		if out, err := cmd.Output(); err == nil {
			fields := strings.Fields(string(out))
			if len(fields) == 2 {
				if cols, err := strconv.Atoi(fields[1]); err == nil && cols >= 40 {
					if cols > 100 {
						return 100
					}
					return cols
				}
			}
		}
	}
	return 72
}

func loadClient() (*config.Session, *qwen.Client) {
	sess, err := config.LoadSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load session: %v (run wen login first)\n", err)
		os.Exit(1)
	}
	c := qwen.NewClient(sess)
	c.OnWAF = func(punishURL string) error {
		fmt.Fprintf(os.Stderr, "\n%s\n", yellow("WAF captcha triggered. Opening Chromium to solve..."))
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

func confirmTool(in *bufio.Reader, auto *bool, tc qwen.ToolCall) bool {
	if *auto || !tools.IsMutating(tc.Name) {
		return true
	}
	fmt.Fprintf(os.Stderr, "  %s ", yellow("Allow? [y/N/a(lways)]:"))
	line, err := in.ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "a", "always":
		*auto = true
		return true
	default:
		return false
	}
}

func printShellPreview(out string) {
	if out == "" || out == "(no output)" {
		return
	}
	lines := strings.Split(out, "\n")
	limit := 6
	for i := 0; i < len(lines) && i < limit; i++ {
		line := lines[i]
		if len(line) > 120 {
			line = line[:120] + "..."
		}
		fmt.Fprintf(os.Stderr, "     %s\n", dim(line))
	}
	if len(lines) > limit {
		fmt.Fprintf(os.Stderr, "     %s\n", dim(fmt.Sprintf("... (%d more lines)", len(lines)-limit)))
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

func printStatus(c *qwen.Client, model, effort string, showThink, auto bool, chatID string) {
	u, err := c.User()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch user: %v\n", err)
	} else {
		fmt.Printf("User:     %s <%s> (%s)\n", u.Name, u.Email, u.Role)
	}
	p, err := c.Plan()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch plan: %v\n", err)
	} else {
		fmt.Printf("Plan:     %s (%s)\n", p.MemberName, p.MemberType)
		fmt.Printf("Usage:    %d%% remaining (%s)\n", p.RemainingPercent, p.Status)
	}
	if model != "" {
		fmt.Printf("Model:    %s\n", model)
		fmt.Printf("Effort:   %s\n", effort)
		fmt.Printf("Thinking: %v\n", showThink)
		fmt.Printf("Auto:     %v\n", auto)
	}
	if chatID != "" {
		fmt.Printf("Chat:     %s\n", chatID)
	}
}

func listModels(c *qwen.Client, current string, stdin *bufio.Reader, interactive bool) (string, []qwen.Model) {
	models, err := c.Models()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch models: %v\n", err)
		return "", nil
	}
	for i, m := range models {
		mark := "  "
		if m.ID == current {
			mark = green("* ")
		}
		fmt.Printf("%2d.%s%-22s %s  %s\n", i+1, mark, m.ID, m.Name, dim("["+modelTags(m)+"]"))
	}
	if !interactive || stdin == nil {
		return "", models
	}
	fmt.Print("Select # or model ID (blank to keep current): ")
	line, err := stdin.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", models
	}
	choice := strings.TrimSpace(line)
	if choice == "" {
		return "", models
	}
	if idx, perr := strconv.Atoi(choice); perr == nil && idx >= 1 && idx <= len(models) {
		return models[idx-1].ID, models
	}
	return choice, models
}

func printProcesses() {
	ps := tools.Processes()
	if len(ps) == 0 {
		fmt.Println("No shell commands run in this session.")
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
		"Slash commands:",
		"  /help, /?                  Show all commands",
		"  /status                    Show account, usage, model, effort, and chat info",
		"  /models [id|#]             List or switch models (persists)",
		"  /effort [fast|auto|think]  Set reasoning effort (interactive if blank, persists)",
		"  /thinking [on|off]         Show or hide thinking text in CLI (persists)",
		"  /resume [id|#]             List recent chats or resume one",
		"  /ps                        Show shell commands run in this session",
		"  /new                       Start a fresh chat",
		"  /auto                      Toggle auto-approve for mutating tools",
		"  /exit, /quit               Quit wen",
		"",
		"CLI usage:",
		"  wen [-y] [--effort fast|auto|think] [-t|--think] [--auto-think] [--fast] [--hide-thinking] [-m model] [-p prompt]",
		"  wen <login|status|models|model [id]|chats|chat|resume [id]|probe <path>>",
	}, "\n"))
}

func printPromptBox(model, effort string, showThink, auto bool, chatID string) {
	w := termWidth()
	rule := dim(strings.Repeat("─", w))
	effortStr := effort
	if effort != "fast" {
		effortStr = green(effort)
	}
	thinkStr := "off"
	if showThink {
		thinkStr = green("on")
	}
	autoStr := "off"
	if auto {
		autoStr = yellow("on")
	}
	shortID := chatID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	fmt.Printf("\n%s\n%s %s %s %s %s %s %s %s %s\n%s\n%s ",
		rule,
		bold(model),
		dim("·"),
		dim("effort:")+" "+effortStr,
		dim("·"),
		dim("think:")+" "+thinkStr,
		dim("·"),
		dim("auto:")+" "+autoStr,
		dim("·"),
		dim("chat:"+shortID),
		rule,
		cyan(">"),
	)
}

func pickChat(c *qwen.Client, stdin *bufio.Reader) (string, error) {
	chats, err := c.ListChats(1)
	if err != nil {
		return "", err
	}
	if len(chats) == 0 {
		return "", fmt.Errorf("no chats found")
	}
	limit := len(chats)
	if limit > 10 {
		limit = 10
	}
	for i := 0; i < limit; i++ {
		ch := chats[i]
		ts := time.Unix(ch.UpdatedAt, 0).Format("2006-01-02 15:04")
		fmt.Printf("%2d. %s  %s  %s\n", i+1, dim(ch.ID[:8]), dim(ts), ch.Title)
	}
	fmt.Print("Select # or chat ID (blank to cancel): ")
	line, err := stdin.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	choice := strings.TrimSpace(line)
	if choice == "" {
		return "", nil
	}
	if idx, err := strconv.Atoi(choice); err == nil && idx >= 1 && idx <= limit {
		return chats[idx-1].ID, nil
	}
	return choice, nil
}

func printThreadTail(detail *qwen.ChatDetail) {
	fmt.Printf("%s %s (%s) [%s]\n", bold("Resuming"), detail.ID, detail.Title, strings.Join(detail.Models, ","))
	start := 0
	if len(detail.Thread) > 6 {
		start = len(detail.Thread) - 6
		fmt.Println(dim(fmt.Sprintf("... (%d earlier messages omitted)", start)))
	}
	for _, m := range detail.Thread[start:] {
		if m.Role == "function" {
			continue
		}
		fmt.Printf("\n%s\n%s\n", bold("["+m.Role+"]"), m.Content)
	}
}

func runChatLoop(c *qwen.Client, sess *config.Session, model, chatID, parentID, initialPrompt string, autoApprove bool, effort string, showThink, oneShot bool) error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	opts := qwen.StreamOpts{
		Instructions:   fmt.Sprintf("You are wen, a concise terminal coding agent running in %s. Use the wen local tools to inspect, edit, and run commands rather than guessing.", cwd),
		LocalMCP:       tools.Registry(),
		ThinkingMode:   effort,
		ThinkingFormat: "summary",
	}
	stdin := bufio.NewReader(os.Stdin)

	send := func(prompt string) error {
		opts.ThinkingMode = effort
		hasText := false
		inThink := false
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
			if phase == "think" {
				if !showThink {
					return
				}
				if !inThink {
					if hasText {
						fmt.Println()
						hasText = false
					}
					fmt.Printf("%s\n", dim("thinking"))
					if useColor {
						fmt.Print("\033[2m")
					}
					inThink = true
				}
				fmt.Print(text)
				return
			}
			closeThink()
			hasText = true
			fmt.Print(text)
		}

		res, err := c.StreamTurn(chatID, parentID, model, prompt, opts, onDelta)
		closeThink()
		if err != nil {
			if hasText {
				fmt.Println()
			}
			return err
		}
		if res.ResponseID != "" {
			parentID = res.ResponseID
		}

		for len(res.ToolCalls) > 0 {
			if hasText {
				fmt.Println()
				hasText = false
			}
			results := make(map[string][]map[string]string)
			for _, tc := range res.ToolCalls {
				fmt.Fprintf(os.Stderr, "%s %s %s\n", cyan("•"), bold(tc.Name), tools.FormatCall(tc.Name, tc.Params))
				var out string
				var failed bool
				if confirmTool(stdin, &autoApprove, tc) {
					t0 := time.Now()
					out, failed = tools.Execute(cwd, tc.Name, tc.Params)
					elapsed := time.Since(t0).Round(time.Millisecond)
					if failed {
						fmt.Fprintf(os.Stderr, "  %s %s\n", red("└─ error"), dim("("+elapsed.String()+")"))
					} else {
						fmt.Fprintf(os.Stderr, "  %s %s\n", green("└─ ok"), dim("("+elapsed.String()+")"))
					}
					if tc.Name == "run_shell" {
						printShellPreview(out)
					}
				} else {
					out = "Tool call failed: User denied permission"
					fmt.Fprintf(os.Stderr, "  %s\n", yellow("└─ denied"))
				}
				srv := tc.Server
				if srv == "" {
					srv = "wen"
				}
				results[srv] = append(results[srv], map[string]string{tc.Name: out})
			}

			res, err = c.StreamToolResults(chatID, parentID, model, results, opts, onDelta)
			closeThink()
			if err != nil {
				if hasText {
					fmt.Println()
				}
				return err
			}
			if res.ResponseID != "" {
				parentID = res.ResponseID
			}
		}
		if hasText {
			fmt.Println()
		}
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
		printPromptBox(model, effort, showThink, autoApprove, chatID)
		line, err := stdin.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if err == io.EOF {
				break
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
				printStatus(c, model, effort, showThink, autoApprove, chatID)
			case "/ps":
				printProcesses()
			case "/auto":
				autoApprove = !autoApprove
				fmt.Printf("auto-approve: %v\n", autoApprove)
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
					fmt.Printf("Current effort: %s\n", effort)
					fmt.Print("Set effort [fast | auto | think] (blank to keep): ")
					choice, rerr := stdin.ReadString('\n')
					if rerr != nil && rerr != io.EOF {
						return rerr
					}
					arg = strings.TrimSpace(choice)
					if arg == "" {
						break
					}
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
					chosen, models := listModels(c, model, stdin, true)
					if len(models) > 0 {
						cachedModels = models
					}
					if chosen != "" {
						model = chosen
						sess.SelectedModel = model
						_ = config.SaveSession(sess)
						fmt.Printf("model switched to %s\n", model)
					}
					break
				}
				if idx, perr := strconv.Atoi(arg); perr == nil {
					if len(cachedModels) == 0 {
						if models, merr := c.Models(); merr == nil {
							cachedModels = models
						}
					}
					if idx >= 1 && idx <= len(cachedModels) {
						arg = cachedModels[idx-1].ID
					}
				}
				model = arg
				sess.SelectedModel = model
				_ = config.SaveSession(sess)
				fmt.Printf("model switched to %s\n", model)
			case "/new":
				cid, cerr := c.CreateChat(model)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "create chat: %v\n", cerr)
				} else {
					chatID = cid
					parentID = ""
					fmt.Printf("New chat: %s (model: %s)\n", chatID, model)
				}
			case "/resume":
				targetID := arg
				if targetID == "" {
					picked, perr := pickChat(c, stdin)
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
				printThreadTail(detail)
			default:
				fmt.Printf("Unknown command: %s (try /help)\n", cmd)
			}
			if err == io.EOF {
				break
			}
			continue
		}

		if serr := send(trimmed); serr != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", serr)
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
	if !f.oneShot {
		fmt.Printf("%s %s %s\n", bold("wen"), dim("chat:"+cid[:8]), dim("(/help for commands)"))
	}
	if err := runChatLoop(c, sess, model, cid, "", prompt, f.auto, effort, showThink, f.oneShot); err != nil {
		fmt.Fprintf(os.Stderr, "chat error: %v\n", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) < 2 || strings.HasPrefix(os.Args[1], "-") {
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
		printStatus(c, m, resolveEffort(sess, ""), !sess.HideThinking, false, "")

	case "models":
		sess, c := loadClient()
		cur := sess.SelectedModel
		if cur == "" {
			cur = defaultModel
		}
		listModels(c, cur, nil, false)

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
			chatID, err = pickChat(c, bufio.NewReader(os.Stdin))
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
		printThreadTail(detail)
		if err := runChatLoop(c, sess, model, detail.ID, detail.LeafID, f.prompt, f.auto, effort, showThink, f.oneShot); err != nil {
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
