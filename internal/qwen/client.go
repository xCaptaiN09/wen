package qwen

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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

var (
	verRe           = regexp.MustCompile(`qwen-chat-fe/([0-9.]+)/`)
	errUnauthorized = errors.New("Qwen rejected the saved session (401 Unauthorized). Run wen login and try again")
)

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

type UploadedFile struct {
	ID        string `json:"id,omitempty"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	FileType  string `json:"file_type"`
	ShowType  string `json:"showType"`
	FileClass string `json:"file_class"`
	Status    string `json:"status"`
	URL       string `json:"url"`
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
	return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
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
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errUnauthorized
	}
	c.captureCookies(resp)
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
		var failure struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(data, &failure) == nil && errors.Is(parseAPIError(failure.Data), errUnauthorized) {
			return errUnauthorized
		}
		return errors.New("empty access_token in refresh response")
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

func (c *Client) newRequest(ctx context.Context, method, fullURL string, body io.Reader) (*http.Request, error) {
	if err := c.EnsureToken(); err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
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
	req, err := c.newRequest(context.Background(), method, fullURL, body)
	if err != nil {
		return nil, err
	}
	return c.checkResponse(c.http.Do(req))
}

func (c *Client) DoStreamURL(method, fullURL string, body io.Reader) (*http.Response, error) {
	return c.DoStreamURLCtx(context.Background(), method, fullURL, body)
}

func (c *Client) DoStreamURLCtx(ctx context.Context, method, fullURL string, body io.Reader) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Accel-Buffering", "no")
	return c.checkResponse(c.streamHTTP.Do(req))
}

func (c *Client) checkResponse(resp *http.Response, err error) (*http.Response, error) {
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, errUnauthorized
	}
	c.captureCookies(resp)
	return resp, nil
}

func (c *Client) GetRaw(path string) (int, []byte, error) {
	if !strings.HasPrefix(path, "/") {
		return 0, nil, errors.New("request path must start with /")
	}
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

func imageMime(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return "image/png"
	}
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func ossPathEscape(p string) string {
	parts := strings.Split(strings.TrimLeft(p, "/"), "/")
	for i, seg := range parts {
		parts[i] = strings.ReplaceAll(url.PathEscape(seg), "+", "%20")
	}
	return strings.Join(parts, "/")
}

func (c *Client) UploadImage(ctx context.Context, path string) (*UploadedFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	mime := imageMime(path)

	reqBody, _ := json.Marshal(map[string]string{
		"filename": name,
		"filesize": strconv.Itoa(len(data)),
		"filetype": "image",
	})

	type stsPayload struct {
		AccessKeyID     string `json:"access_key_id"`
		AccessKeySecret string `json:"access_key_secret"`
		SecurityToken   string `json:"security_token"`
		BucketName      string `json:"bucketname"`
		Region          string `json:"region"`
		Endpoint        string `json:"endpoint"`
		FileID          string `json:"file_id"`
		FilePath        string `json:"file_path"`
		FileURL         string `json:"file_url"`
	}

	var sts stsPayload
	var lastErr error
	for _, ep := range []string{"/api/v2/files/getstsToken", "/api/v1/files/getstsToken"} {
		resp, err := c.DoURL(http.MethodPost, BaseURL+ep, bytes.NewReader(reqBody))
		if err != nil {
			if errors.Is(err, errUnauthorized) {
				return nil, err
			}
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("%s returned %d: %s", ep, resp.StatusCode, string(raw))
			continue
		}
		var env struct {
			Success bool            `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		if json.Unmarshal(raw, &env) != nil || !env.Success {
			lastErr = fmt.Errorf("%s failed: %s", ep, string(raw))
			continue
		}
		if err := json.Unmarshal(env.Data, &sts); err != nil {
			lastErr = err
			continue
		}
		if sts.FilePath != "" && sts.AccessKeyID != "" {
			lastErr = nil
			break
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}

	endpoint := strings.TrimPrefix(strings.TrimPrefix(sts.Endpoint, "https://"), "http://")
	endpoint = strings.TrimRight(endpoint, "/")
	region := strings.TrimPrefix(sts.Region, "oss-")
	escapedObj := ossPathEscape(sts.FilePath)
	putURL := fmt.Sprintf("https://%s.%s/%s", sts.BucketName, endpoint, escapedObj)

	now := time.Now().UTC()
	dateISO := now.Format("20060102T150405Z")
	dateDay := now.Format("20060102")
	payloadHash := "UNSIGNED-PAYLOAD"

	headers := map[string]string{
		"content-type":         mime,
		"x-oss-content-sha256": payloadHash,
		"x-oss-date":           dateISO,
		"x-oss-security-token": sts.SecurityToken,
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.TrimSpace(headers[k]))
		canonHeaders.WriteByte('\n')
	}

	canonURI := fmt.Sprintf("/%s/%s", sts.BucketName, escapedObj)
	canonReq := strings.Join([]string{
		"PUT",
		canonURI,
		"",
		canonHeaders.String(),
		"",
		payloadHash,
	}, "\n")

	canonHash := sha256.Sum256([]byte(canonReq))
	scope := fmt.Sprintf("%s/%s/oss/aliyun_v4_request", dateDay, region)
	strToSign := strings.Join([]string{
		"OSS4-HMAC-SHA256",
		dateISO,
		scope,
		hex.EncodeToString(canonHash[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("aliyun_v4"+sts.AccessKeySecret), dateDay)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "oss")
	kSigning := hmacSHA256(kService, "aliyun_v4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, strToSign))

	authHeader := fmt.Sprintf("OSS4-HMAC-SHA256 Credential=%s/%s,Signature=%s", sts.AccessKeyID, scope, sig)

	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	putReq.Header.Set("Content-Type", mime)
	putReq.Header.Set("x-oss-content-sha256", payloadHash)
	putReq.Header.Set("x-oss-date", dateISO)
	putReq.Header.Set("x-oss-security-token", sts.SecurityToken)
	putReq.Header.Set("Authorization", authHeader)

	putResp, err := c.http.Do(putReq)
	if err != nil {
		return nil, fmt.Errorf("oss upload: %w", err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		return nil, fmt.Errorf("oss upload returned %d: %s", putResp.StatusCode, string(putBody))
	}

	cdnURL := sts.FileURL
	if cdnURL == "" {
		cdnURL = putURL
	}
	return &UploadedFile{
		ID:        sts.FileID,
		Type:      "image",
		Name:      name,
		FileType:  mime,
		ShowType:  "image",
		FileClass: "vision",
		Status:    "uploaded",
		URL:       cdnURL,
	}, nil
}
