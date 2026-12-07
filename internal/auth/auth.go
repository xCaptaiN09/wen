package auth

import (
	"bufio"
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

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func launchChromium(targetURL string) (*exec.Cmd, int, error) {
	cfgDir, err := config.Dir()
	if err != nil {
		return nil, 0, err
	}
	browserDir := filepath.Join(cfgDir, "browser")

	bin := "/usr/bin/chromium"
	if found, ok := launcher.LookPath(); ok {
		bin = found
	}

	port, err := freePort()
	if err != nil {
		return nil, 0, fmt.Errorf("pick port: %w", err)
	}

	cmd := exec.Command(
		bin,
		"--user-data-dir="+browserDir,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--no-first-run",
		"--no-default-browser-check",
		targetURL,
	)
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
	cmd, port, err := launchChromium("https://chat.qwen.ai")
	if err != nil {
		return nil, err
	}

	fmt.Print("Log in to Qwen Chat in Chromium, then press Enter here...")
	bufio.NewScanner(os.Stdin).Scan()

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

	sess := &config.Session{
		Token:     token,
		Cookies:   cookieMap,
		UserAgent: ua,
	}
	if err := config.SaveSession(sess); err != nil {
		return nil, fmt.Errorf("save session: %w", err)
	}
	return sess, nil
}

func SolveCaptcha(punishURL string, sess *config.Session) error {
	cmd, port, err := launchChromium(punishURL)
	if err != nil {
		return err
	}

	browser, page, err := connectDebugger(cmd, port)
	if err != nil {
		return err
	}

	prevX5 := ""
	if sess.Cookies != nil {
		prevX5 = sess.Cookies["x5sec"]
	}

	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		cookies, err := page.Cookies([]string{"https://chat.qwen.ai"})
		if err != nil {
			_ = browser.Close()
			_ = cmd.Wait()
			return fmt.Errorf("browser closed before captcha solved: %w", err)
		}
		var newX5 string
		for _, ck := range cookies {
			if ck.Name == "x5sec" {
				newX5 = ck.Value
				break
			}
		}
		if newX5 != "" && newX5 != prevX5 {
			if sess.Cookies == nil {
				sess.Cookies = make(map[string]string, len(cookies))
			}
			for _, ck := range cookies {
				if ck.Value != "" {
					sess.Cookies[ck.Name] = ck.Value
				}
			}
			_ = browser.Close()
			_ = cmd.Wait()
			return config.SaveSession(sess)
		}
		time.Sleep(500 * time.Millisecond)
	}

	_ = browser.Close()
	_ = cmd.Wait()
	return fmt.Errorf("timed out waiting for captcha x5sec cookie")
}
