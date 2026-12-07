package qwen

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/xCaptaiN09/wen/internal/config"
)

const (
	BaseURL        = "https://chat.qwen.ai"
	AuthURL        = "https://auth.qwen.ai"
	MemberURL      = "https://sg-member.qwen.com"
	EntitlementURL = "https://sg-entitlement.qwen.com"
	defaultVersion = "0.3.57"
)

var verRe = regexp.MustCompile(`qwen-chat-fe/([0-9.]+)/`)

type Client struct {
	http       *http.Client
	streamHTTP *http.Client
	session    *config.Session
	mu         sync.Mutex
	cookieMu   sync.Mutex
	version    string
	OnWAF      func(punishURL string) error
}

type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Info struct {
		Meta struct {
			ShortDescription string `json:"short_description"`
			MaxContextLength int    `json:"max_context_length"`
			AutoThinking     bool   `json:"auto_thinking"`
			ThinkingFormat   string `json:"thinking_format"`
			Capabilities     struct {
				Vision   bool `json:"vision"`
				Thinking bool `json:"thinking"`
				Search   bool `json:"search"`
			} `json:"capabilities"`
		} `json:"meta"`
	} `json:"info"`
}

type modelsResp struct {
	Data struct {
		Data []Model `json:"data"`
	} `json:"data"`
}

type UserInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
	Tier  string `json:"tier"`
}

type PlanStatus struct {
	MemberType       string `json:"memberType"`
	MemberName       string `json:"memberName"`
	RemainingPercent int    `json:"remainingPercent"`
	Status           string `json:"status"`
}

func newTransport(headerTimeout time.Duration) *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       90 * time.Second,
	}
}

func NewClient(sess *config.Session) *Client {
	return &Client{
		http:       &http.Client{Timeout: 60 * time.Second, Transport: newTransport(30 * time.Second)},
		streamHTTP: &http.Client{Transport: newTransport(60 * time.Second)},
		session:    sess,
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (c *Client) userAgent() string {
	if c.session.UserAgent != "" {
		return c.session.UserAgent
	}
	return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
}

func (c *Client) feVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version != "" {
		return c.version
	}
	req, err := http.NewRequest(http.MethodGet, BaseURL+"/", nil)
	if err == nil {
		req.Header.Set("User-Agent", c.userAgent())
		if resp, err := c.http.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
			resp.Body.Close()
			if m := verRe.FindSubmatch(body); len(m) == 2 {
				c.version = string(m[1])
				return c.version
			}
		}
	}
	c.version = defaultVersion
	return c.version
}

func jwtExp(tok string) int64 {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

func (c *Client) EnsureToken() error {
	exp := jwtExp(c.session.Token)
	if exp == 0 || exp-time.Now().Unix() >= 120 {
		return nil
	}
	return c.Refresh()
}

func (c *Client) captureCookies(resp *http.Response) {
	if resp == nil {
		return
	}
	incoming := resp.Cookies()
	if len(incoming) == 0 {
		return
	}

	c.cookieMu.Lock()
	if c.session.Cookies == nil {
		c.session.Cookies = make(map[string]string)
	}
	changed := false
	for _, ck := range incoming {
		if ck.MaxAge < 0 && ck.Value == "" {
			if _, ok := c.session.Cookies[ck.Name]; ok {
				delete(c.session.Cookies, ck.Name)
				changed = true
			}
			continue
		}
		if ck.Value != "" && c.session.Cookies[ck.Name] != ck.Value {
			c.session.Cookies[ck.Name] = ck.Value
			changed = true
		}
	}
	if changed {
		_ = config.SaveSession(c.session)
	}
	c.cookieMu.Unlock()
}

func (c *Client) Refresh() error {
	req, err := http.NewRequest(http.MethodGet, AuthURL+"/api/v2/auths/refresh", nil)
	if err != nil {
		return err
	}
	c.setCommonHeaders(req, false, false)
	req.Header.Set("x-request-origin", BaseURL)

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	c.captureCookies(resp)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("refresh returned %d: %s", resp.StatusCode, string(data))
	}

	var out struct {
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	if out.Data.AccessToken == "" {
		return fmt.Errorf("empty access_token in refresh response: %s", string(data))
	}

	c.cookieMu.Lock()
	c.session.Token = out.Data.AccessToken
	if c.session.Cookies == nil {
		c.session.Cookies = make(map[string]string)
	}
	if out.Data.RefreshToken != "" {
		c.session.Cookies["refresh_token"] = out.Data.RefreshToken
	}
	err = config.SaveSession(c.session)
	c.cookieMu.Unlock()
	return err
}

func (c *Client) setCommonHeaders(req *http.Request, hasBody, withAuth bool) {
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Referer", BaseURL+"/")
	req.Header.Set("Origin", BaseURL)
	req.Header.Set("source", "web")
	req.Header.Set("Version", c.feVersion())
	req.Header.Set("Timezone", time.Now().Format("Mon Jan 02 2006 15:04:05 GMT-0700"))
	req.Header.Set("X-Request-Id", newUUID())
	if req.URL != nil && strings.HasPrefix(req.URL.Host, "chat.qwen.ai") {
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	} else {
		req.Header.Set("Sec-Fetch-Site", "same-site")
	}
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")

	c.cookieMu.Lock()
	tok := c.session.Token
	if withAuth && tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	parts := make([]string, 0, len(c.session.Cookies)+1)
	hasTokenCookie := false
	for k, v := range c.session.Cookies {
		if k == "token" && tok != "" {
			parts = append(parts, "token="+tok)
			hasTokenCookie = true
			continue
		}
		parts = append(parts, k+"="+v)
	}
	c.cookieMu.Unlock()

	if !hasTokenCookie && tok != "" {
		parts = append(parts, "token="+tok)
	}
	if len(parts) > 0 {
		req.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}

func (c *Client) newRequest(method, fullURL string, body io.Reader) (*http.Request, error) {
	if err := c.EnsureToken(); err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return nil, err
	}
	c.setCommonHeaders(req, body != nil, true)
	if strings.Contains(fullURL, "/auths/") {
		req.Header.Set("x-request-origin", BaseURL)
	}
	return req, nil
}

func (c *Client) DoURL(method, fullURL string, body io.Reader) (*http.Response, error) {
	req, err := c.newRequest(method, fullURL, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err == nil {
		c.captureCookies(resp)
	}
	return resp, err
}

func (c *Client) DoStreamURL(method, fullURL string, body io.Reader) (*http.Response, error) {
	req, err := c.newRequest(method, fullURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Accel-Buffering", "no")
	resp, err := c.streamHTTP.Do(req)
	if err == nil {
		c.captureCookies(resp)
	}
	return resp, err
}

func (c *Client) GetRaw(path string) (int, []byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := c.DoURL(http.MethodGet, BaseURL+path, nil)
		if err != nil {
			return 0, nil, err
		}
		data, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr != nil {
			return resp.StatusCode, nil, rerr
		}
		if werr := extractWAFError(data); werr != nil {
			if attempt == 0 && c.OnWAF != nil && c.OnWAF(werr.URL) == nil {
				continue
			}
			return resp.StatusCode, data, werr
		}
		return resp.StatusCode, data, nil
	}
	return 0, nil, fmt.Errorf("unexpected retry termination")
}

func (c *Client) Models() ([]Model, error) {
	code, data, err := c.GetRaw("/api/v2/models")
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v2/models returned %d: %s", code, string(data))
	}
	var out modelsResp
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out.Data.Data, nil
}

func (c *Client) User() (*UserInfo, error) {
	code, data, err := c.GetRaw("/api/v2/auths/")
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v2/auths/ returned %d: %s", code, string(data))
	}
	var out struct {
		Data UserInfo `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

func (c *Client) Plan() (*PlanStatus, error) {
	q := url.Values{
		"biz_id":      {"ai_qwen"},
		"chat_client": {"h5"},
		"device":      {"pc"},
		"fr":          {"pc"},
		"pr":          {"qwen-i18n"},
		"la":          {"en-US"},
		"tz":          {"Asia/Calcutta"},
		"wv":          {c.feVersion()},
	}.Encode()

	resp, err := c.DoURL(http.MethodPost, MemberURL+"/api/member/level/query?"+q, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	mBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	var mOut struct {
		Data struct {
			MemberType string `json:"memberType"`
			MemberName string `json:"memberName"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mBody, &mOut); err != nil {
		return nil, err
	}

	uResp, err := c.DoURL(http.MethodGet, EntitlementURL+"/api/entitlement/agent/usage?"+q, nil)
	if err != nil {
		return nil, err
	}
	uBody, _ := io.ReadAll(uResp.Body)
	uResp.Body.Close()

	var uOut struct {
		Data struct {
			Status           string `json:"status"`
			RemainingPercent int    `json:"remainingPercent"`
		} `json:"data"`
	}
	if err := json.Unmarshal(uBody, &uOut); err != nil {
		return nil, err
	}

	return &PlanStatus{
		MemberType:       mOut.Data.MemberType,
		MemberName:       mOut.Data.MemberName,
		RemainingPercent: uOut.Data.RemainingPercent,
		Status:           uOut.Data.Status,
	}, nil
}
