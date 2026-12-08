package auth

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/xCaptaiN09/wen/internal/config"
)

func readStdinLine() string {
	var buf []byte
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				break
			}
			if b[0] != '\r' {
				buf = append(buf, b[0])
			}
		}
		if err != nil {
			break
		}
	}
	return strings.TrimSpace(string(buf))
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func launchChromium(targetURL string, debug, headless bool) (*exec.Cmd, int, error) {
	cfgDir, err := config.Dir()
	if err != nil {
		return nil, 0, err
	}
	browserDir := filepath.Join(cfgDir, "browser")

	bin := "/usr/bin/chromium"
	if found, ok := launcher.LookPath(); ok {
		bin = found
	}

	args := []string{
		"--user-data-dir=" + browserDir,
		"--no-first-run",
		"--no-default-browser-check",
	}
	port := 0
	if debug {
		port, err = freePort()
		if err != nil {
			return nil, 0, fmt.Errorf("pick port: %w", err)
		}
		args = append(args, fmt.Sprintf("--remote-debugging-port=%d", port))
	}
	if headless {
		args = append(args, "--headless=new")
	}
	args = append(args, targetURL)

	cmd := exec.Command(bin, args...)
	if err := cmd.Start(); err != nil {
		return nil, 0, fmt.Errorf("launch chromium: %w", err)
	}
	return cmd, port, nil
}

func connectDebugger(cmd *exec.Cmd, port int) (*rod.Browser, *rod.Page, error) {
	httpClient := &http.Client{Timeout: 2 * time.Second}
	var wsURL string
	var lastErr error
	for i := 0; i < 25; i++ {
		resp, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
		if err == nil {
			var ver struct {
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			decErr := json.NewDecoder(resp.Body).Decode(&ver)
			resp.Body.Close()
			if decErr == nil && ver.WebSocketDebuggerURL != "" {
				wsURL = ver.WebSocketDebuggerURL
				break
			}
			lastErr = decErr
		} else {
			lastErr = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	if wsURL == "" {
		_ = cmd.Process.Kill()
		return nil, nil, fmt.Errorf("connect debugger: %w", lastErr)
	}

	browser := rod.New().ControlURL(wsURL)
	if err := browser.Connect(); err != nil {
		_ = cmd.Process.Kill()
		return nil, nil, fmt.Errorf("connect browser: %w", err)
	}

	pages, err := browser.Pages()
	if err != nil || len(pages) == 0 {
		_ = browser.Close()
		return nil, nil, fmt.Errorf("no open tabs found: %w", err)
	}

	page := pages[0]
	for _, p := range pages {
		res, evalErr := p.Eval("() => location.href")
		if evalErr == nil && strings.Contains(res.Value.Str(), "chat.qwen.ai") {
			page = p
			break
		}
	}
	return browser, page, nil
}

func Login() (*config.Session, error) {
	cmd, port, err := launchChromium("https://chat.qwen.ai", true, false)
	if err != nil {
		return nil, err
	}

	fmt.Print("Log in to Qwen Chat in Chromium (send a test message if needed), then press Enter here...")
	readStdinLine()

	browser, page, err := connectDebugger(cmd, port)
	if err != nil {
		return nil, err
	}

	cookies, err := page.Cookies([]string{"https://chat.qwen.ai"})
	if err != nil {
		_ = browser.Close()
		return nil, fmt.Errorf("read cookies: %w", err)
	}

	cookieMap := make(map[string]string, len(cookies))
	cookieNames := make([]string, 0, len(cookies))
	for _, c := range cookies {
		cookieMap[c.Name] = c.Value
		cookieNames = append(cookieNames, c.Name)
	}

	tokRes, err := page.Eval("() => localStorage.getItem(\"token\") || \"\"")
	if err != nil {
		_ = browser.Close()
		return nil, fmt.Errorf("read token: %w", err)
	}
	token := tokRes.Value.Str()
	if token == "" {
		token = cookieMap["token"]
	}

	uaRes, err := page.Eval("() => navigator.userAgent")
	if err != nil {
		_ = browser.Close()
		return nil, fmt.Errorf("read user agent: %w", err)
	}
	ua := uaRes.Value.Str()

	_ = browser.Close()
	_ = cmd.Wait()

	if token == "" {
		return nil, fmt.Errorf("no session token found (cookies seen: %v)", cookieNames)
	}

	sess, err := config.LoadSession()
	if err != nil {
		sess = &config.Session{}
	}
	sess.Token = token
	sess.Cookies = cookieMap
	sess.UserAgent = ua
	if err := config.SaveSession(sess); err != nil {
		return nil, fmt.Errorf("save session: %w", err)
	}
	return sess, nil
}

func SolveCaptcha(_ string, sess *config.Session) error {
	cmd, _, err := launchChromium("https://chat.qwen.ai", false, false)
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "Send a quick message in chat.qwen.ai (solve any slider if prompted), then close Chromium.")
	_ = cmd.Wait()

	dCmd, port, err := launchChromium("about:blank", true, true)
	if err != nil {
		return err
	}

	browser, page, err := connectDebugger(dCmd, port)
	if err != nil {
		return err
	}

	cookies, err := page.Cookies([]string{"https://chat.qwen.ai"})
	if uaRes, uerr := page.Eval("() => navigator.userAgent"); uerr == nil {
		if ua := strings.ReplaceAll(uaRes.Value.Str(), "HeadlessChrome/", "Chrome/"); ua != "" {
			sess.UserAgent = ua
		}
	}
	_ = browser.Close()
	_ = dCmd.Wait()
	if err != nil {
		return fmt.Errorf("read cookies after captcha: %w", err)
	}

	var newX5 string
	if sess.Cookies == nil {
		sess.Cookies = make(map[string]string, len(cookies))
	}
	for _, ck := range cookies {
		if ck.Name == "x5sec" {
			newX5 = ck.Value
		}
		if ck.Value != "" {
			sess.Cookies[ck.Name] = ck.Value
		}
	}
	if newX5 == "" {
		return fmt.Errorf("x5sec cookie missing; send a message in chat.qwen.ai before closing")
	}
	return config.SaveSession(sess)
}
