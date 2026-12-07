package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/xCaptaiN09/wen/internal/auth"
	"github.com/xCaptaiN09/wen/internal/config"
	"github.com/xCaptaiN09/wen/internal/qwen"
	"github.com/xCaptaiN09/wen/internal/tools"
)

const defaultModel = "qwen3.7-plus"

func loadClient() (*config.Session, *qwen.Client) {
	sess, err := config.LoadSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "load session: %v (run wen login first)\n", err)
		os.Exit(1)
	}
	return sess, qwen.NewClient(sess)
}

func confirmTool(in *bufio.Reader, auto *bool, tc qwen.ToolCall) bool {
	if *auto || !tools.IsMutating(tc.Name) {
		return true
	}
	fmt.Fprintf(os.Stderr, "Allow %s %s? [y/N/a(lways)]: ", tc.Name, strings.TrimSpace(string(tc.Params)))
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

func handleWAF(sess *config.Session, err error) bool {
	var wafErr *qwen.WAFError
	if !errors.As(err, &wafErr) {
		return false
	}
	fmt.Fprintf(os.Stderr, "\nWAF captcha triggered. Opening Chromium to solve...\n")
	if serr := auth.SolveCaptcha(wafErr.URL, sess); serr != nil {
		fmt.Fprintf(os.Stderr, "captcha error: %v\n", serr)
		return false
	}
	return true
}

func runChatLoop(c *qwen.Client, sess *config.Session, model, chatID, parentID, initialPrompt string, autoApprove bool) error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	opts := qwen.StreamOpts{
		Instructions: fmt.Sprintf("You are wen, a concise terminal coding agent running in %s. Use the wen local tools to inspect, edit, and run commands rather than guessing.", cwd),
		LocalMCP:     tools.Registry(),
	}
	stdin := bufio.NewReader(os.Stdin)

	send := func(prompt string) error {
		hasText := false
		onDelta := func(phase, text string) {
			if phase == "think" {
				return
			}
			hasText = true
			fmt.Print(text)
		}

		res, err := c.StreamTurn(chatID, parentID, model, prompt, opts, onDelta)
		if err != nil && handleWAF(sess, err) {
			hasText = false
			res, err = c.StreamTurn(chatID, parentID, model, prompt, opts, onDelta)
		}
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
				fmt.Fprintf(os.Stderr, "[tool] %s %s\n", tc.Name, strings.TrimSpace(string(tc.Params)))
				var out string
				if confirmTool(stdin, &autoApprove, tc) {
					out = tools.Execute(cwd, tc.Name, tc.Params)
				} else {
					out = "Tool call failed: User denied permission"
				}
				srv := tc.Server
				if srv == "" {
					srv = "wen"
				}
				results[srv] = append(results[srv], map[string]string{tc.Name: out})
			}

			res, err = c.StreamToolResults(chatID, parentID, model, results, opts, onDelta)
			if err != nil && handleWAF(sess, err) {
				hasText = false
				res, err = c.StreamToolResults(chatID, parentID, model, results, opts, onDelta)
			}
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
	}

	for {
		fmt.Print("\n> ")
		line, err := stdin.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "/exit" || trimmed == "/quit" {
			break
		}
		if trimmed == "/auto" {
			autoApprove = !autoApprove
			fmt.Printf("auto-approve: %v\n", autoApprove)
		} else if trimmed != "" {
			if serr := send(trimmed); serr != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", serr)
			}
		}
		if err == io.EOF {
			break
		}
	}
	return nil
}

func parseChatArgs(args []string) (model string, auto bool, rest []string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-y", "--yes":
			auto = true
		case "-m", "--model":
			if i+1 < len(args) {
				i++
				model = args[i]
			}
		default:
			rest = append(rest, args[i])
		}
	}
	return model, auto, rest
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("Usage: wen <login|status|models|chats|chat|resume|probe>")
		os.Exit(1)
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
		_, c := loadClient()
		u, err := c.User()
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch user: %v\n", err)
			os.Exit(1)
		}
		p, err := c.Plan()
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch plan: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("User:   %s <%s> (%s)\n", u.Name, u.Email, u.Role)
		fmt.Printf("Plan:   %s (%s)\n", p.MemberName, p.MemberType)
		fmt.Printf("Usage:  %d%% remaining (%s)\n", p.RemainingPercent, p.Status)

	case "models":
		_, c := loadClient()
		models, err := c.Models()
		if err != nil {
			fmt.Fprintf(os.Stderr, "fetch models: %v\n", err)
			os.Exit(1)
		}
		for _, m := range models {
			fmt.Printf("%-20s %s\n", m.ID, m.Name)
		}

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
		sess, c := loadClient()
		flagModel, auto, rest := parseChatArgs(os.Args[2:])
		model := flagModel
		if model == "" {
			model = sess.SelectedModel
		}
		if model == "" {
			model = defaultModel
		}
		cid, err := c.CreateChat(model)
		if err != nil && handleWAF(sess, err) {
			cid, err = c.CreateChat(model)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "create chat: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Chat: %s (model: %s)\n", cid, model)
		if err := runChatLoop(c, sess, model, cid, "", strings.Join(rest, " "), auto); err != nil {
			fmt.Fprintf(os.Stderr, "chat error: %v\n", err)
			os.Exit(1)
		}

	case "resume":
		flagModel, auto, rest := parseChatArgs(os.Args[2:])
		if len(rest) < 1 {
			fmt.Println("Usage: wen resume [-y] [-m model] <chat-id>")
			os.Exit(1)
		}
		sess, c := loadClient()
		detail, err := c.GetChat(rest[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "load chat: %v\n", err)
			os.Exit(1)
		}
		model := flagModel
		if model == "" && len(detail.Models) > 0 && detail.Models[0] != "" {
			model = detail.Models[0]
		}
		if model == "" {
			model = sess.SelectedModel
		}
		if model == "" {
			model = defaultModel
		}
		fmt.Printf("Resuming %s (%s) [%s]\n", detail.ID, detail.Title, model)
		for _, m := range detail.Thread {
			fmt.Printf("\n[%s]\n%s\n", m.Role, m.Content)
		}
		if err := runChatLoop(c, sess, model, detail.ID, detail.LeafID, "", auto); err != nil {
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

	default:
		fmt.Printf("Unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}
