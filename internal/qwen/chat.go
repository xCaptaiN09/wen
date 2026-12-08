package qwen

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type ChatSummary struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	UpdatedAt int64  `json:"updated_at"`
	CreatedAt int64  `json:"created_at"`
}

type HistoryMessage struct {
	ID          string          `json:"id"`
	Role        string          `json:"role"`
	RawContent  json.RawMessage `json:"content"`
	Content     string          `json:"-"`
	Models      []string        `json:"models"`
	ParentID    *string         `json:"parentId"`
	ChildrenIDs []string        `json:"childrenIds"`
	Timestamp   int64           `json:"timestamp"`
	ContentList []struct {
		Content string `json:"content"`
		Phase   string `json:"phase"`
	} `json:"content_list"`
}

type ChatDetail struct {
	ID     string
	Title  string
	Models []string
	LeafID string
	Thread []HistoryMessage
}

type ToolCall struct {
	Server string
	Name   string
	Params json.RawMessage
}

type StreamResult struct {
	ResponseID string
	ToolCalls  []ToolCall
}

type StreamOpts struct {
	Instructions   string
	LocalMCP       map[string]any
	ThinkingMode   string // "fast", "auto", "think"
	ThinkingFormat string
}

type WAFError struct {
	URL string
}

func (e *WAFError) Error() string {
	return "WAF captcha required: " + e.URL
}

func extractWAFError(body []byte) *WAFError {
	var top struct {
		URL  string `json:"url"`
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		return nil
	}
	u := top.URL
	if u == "" {
		u = top.Data.URL
	}
	if strings.Contains(u, "_____tmd_____/punish") {
		return &WAFError{URL: u}
	}
	return nil
}

type apiErrorData struct {
	Code         string `json:"code"`
	ErrorCode    string `json:"errorCode"`
	Details      string `json:"details"`
	Message      string `json:"message"`
	ErrorMessage string `json:"errorMessage"`
}

func parseAPIError(raw json.RawMessage) error {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && s != "" {
		if isUnauthorized(s) {
			return errUnauthorized
		}
		return errors.New(s)
	}
	var e apiErrorData
	if err := json.Unmarshal(raw, &e); err == nil {
		code := e.Code
		if code == "" {
			code = e.ErrorCode
		}
		msg := e.Details
		if msg == "" {
			msg = e.Message
		}
		if msg == "" {
			msg = e.ErrorMessage
		}
		if isUnauthorized(code) || isUnauthorized(msg) {
			return errUnauthorized
		}
		if code != "" && msg != "" {
			return errors.New(code + ": " + msg)
		}
		if code != "" {
			return errors.New(code)
		}
		if msg != "" {
			return errors.New(msg)
		}
	}
	return errors.New(string(raw))
}

func isUnauthorized(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "unauthorized", "401", "401 unauthorized":
		return true
	default:
		return false
	}
}

func buildFeatureConfig(opts StreamOpts, includeMCP bool) map[string]any {
	mode := strings.ToLower(strings.TrimSpace(opts.ThinkingMode))
	thinkingEnabled := mode == "think" || mode == "auto" || mode == "on"
	fc := map[string]any{
		"thinking_enabled": thinkingEnabled,
		"output_schema":    "phase",
		"research_mode":    "normal",
	}
	if thinkingEnabled {
		fc["auto_thinking"] = mode == "auto"
		if opts.ThinkingFormat != "" {
			fc["thinking_format"] = opts.ThinkingFormat
		}
	}
	if opts.Instructions != "" {
		fc["instructions"] = opts.Instructions
	}
	if includeMCP && len(opts.LocalMCP) > 0 {
		fc["local_mcp"] = opts.LocalMCP
	}
	return fc
}

func (c *Client) CreateChat(model string) (string, error) {
	payload := map[string]any{
		"title":     "New Chat",
		"models":    []string{model},
		"chat_mode": "normal",
		"chat_type": "t2t",
		"timestamp": time.Now().Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := c.DoURL(http.MethodPost, BaseURL+"/api/v2/chats/new", bytes.NewReader(raw))
		if err != nil {
			return "", err
		}
		body, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return "", err
		}
		if werr := extractWAFError(body); werr != nil {
			if attempt == 0 && c.OnWAF != nil {
				if wafErr := c.OnWAF(werr.URL); wafErr != nil {
					return "", wafErr
				}
				continue
			}
			return "", werr
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("POST /api/v2/chats/new returned %d: %s", resp.StatusCode, string(body))
		}
		break
	}

	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", err
	}
	if !env.Success {
		return "", fmt.Errorf("create chat failed: %w", parseAPIError(env.Data))
	}
	var d struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &d); err != nil {
		return "", err
	}
	if d.ID == "" {
		return "", fmt.Errorf("missing chat id in response: %s", string(body))
	}
	return d.ID, nil
}

func (c *Client) StreamTurn(chatID, parentID, model, prompt string, opts StreamOpts, onDelta func(phase, content string)) (StreamResult, error) {
	return c.StreamTurnCtx(context.Background(), chatID, parentID, model, prompt, nil, opts, onDelta)
}

func (c *Client) StreamTurnCtx(ctx context.Context, chatID, parentID, model, prompt string, files []UploadedFile, opts StreamOpts, onDelta func(phase, content string)) (StreamResult, error) {
	var pPtr *string
	if parentID != "" {
		pPtr = &parentID
	}
	ts := time.Now().Unix()
	fc := buildFeatureConfig(opts, true)
	if files == nil {
		files = []UploadedFile{}
	}

	payload := map[string]any{
		"stream":             true,
		"version":            "2.1",
		"incremental_output": true,
		"chat_id":            chatID,
		"chat_mode":          "normal",
		"model":              model,
		"parent_id":          pPtr,
		"timestamp":          ts,
		"messages": []map[string]any{
			{
				"fid":            newUUID(),
				"parentId":       pPtr,
				"childrenIds":    []string{},
				"role":           "user",
				"content":        prompt,
				"user_action":    "chat",
				"files":          files,
				"timestamp":      ts,
				"models":         []string{model},
				"chat_type":      "t2t",
				"sub_chat_type":  "t2t",
				"feature_config": fc,
				"extra": map[string]any{
					"meta": map[string]any{
						"subChatType": "t2t",
					},
				},
			},
		},
	}
	return c.postCompletionStreamCtx(ctx, chatID, payload, onDelta)
}

func (c *Client) StreamToolResults(chatID, parentID, model string, results map[string][]map[string]string, opts StreamOpts, onDelta func(phase, content string)) (StreamResult, error) {
	return c.StreamToolResultsCtx(context.Background(), chatID, parentID, model, results, opts, onDelta)
}

func (c *Client) StreamToolResultsCtx(ctx context.Context, chatID, parentID, model string, results map[string][]map[string]string, opts StreamOpts, onDelta func(phase, content string)) (StreamResult, error) {
	ts := time.Now().Unix()
	fc := buildFeatureConfig(opts, false)

	payload := map[string]any{
		"stream":             true,
		"version":            "2.1",
		"incremental_output": true,
		"chat_id":            chatID,
		"chat_mode":          "normal",
		"model":              model,
		"parent_id":          parentID,
		"timestamp":          ts,
		"messages": []map[string]any{
			{
				"role":           "function",
				"content":        results,
				"chat_type":      "t2t",
				"sub_chat_type":  "t2t",
				"feature_config": fc,
				"extra": map[string]any{
					"meta": map[string]any{
						"subChatType": "t2t",
					},
				},
			},
		},
	}
	return c.postCompletionStreamCtx(ctx, chatID, payload, onDelta)
}

func (c *Client) postCompletionStreamCtx(ctx context.Context, chatID string, payload map[string]any, onDelta func(phase, content string)) (StreamResult, error) {
	var res StreamResult
	raw, err := json.Marshal(payload)
	if err != nil {
		return res, err
	}

	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		resp, err = c.DoStreamURLCtx(ctx, http.MethodPost, BaseURL+"/api/v2/chat/completions?chat_id="+chatID, bytes.NewReader(raw))
		if err != nil {
			return res, err
		}
		if resp.StatusCode != http.StatusOK {
			errBody, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if werr := extractWAFError(errBody); werr != nil {
				if attempt == 0 && c.OnWAF != nil {
					if wafErr := c.OnWAF(werr.URL); wafErr != nil {
						return res, wafErr
					}
					continue
				}
				return res, werr
			}
			return res, fmt.Errorf("POST /api/v2/chat/completions returned %d: %s", resp.StatusCode, string(errBody))
		}
		ct := resp.Header.Get("Content-Type")
		if !strings.Contains(ct, "text/event-stream") {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if werr := extractWAFError(body); werr != nil {
				if attempt == 0 && c.OnWAF != nil {
					if wafErr := c.OnWAF(werr.URL); wafErr != nil {
						return res, wafErr
					}
					continue
				}
				return res, werr
			}
			var env struct {
				Success bool            `json:"success"`
				Data    json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(body, &env); err == nil && !env.Success {
				return res, fmt.Errorf("completion failed: %w", parseAPIError(env.Data))
			}
			return res, fmt.Errorf("unexpected content-type %q: %s", ct, string(body))
		}
		break
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}

		var frame struct {
			Success         *bool           `json:"success"`
			Data            json.RawMessage `json:"data"`
			Error           json.RawMessage `json:"error"`
			ResponseCreated *struct {
				ResponseID string `json:"response_id"`
			} `json:"response.created"`
			ResponseID string `json:"response_id"`
			Choices    []struct {
				Delta struct {
					Content string          `json:"content"`
					Phase   string          `json:"phase"`
					Status  string          `json:"status"`
					Error   json.RawMessage `json:"error"`
					Extra   *struct {
						LocalMCP map[string][]struct {
							ToolName string          `json:"tool_name"`
							Params   json.RawMessage `json:"params"`
						} `json:"local_mcp"`
					} `json:"extra"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			continue
		}
		if frame.ResponseCreated != nil && frame.ResponseCreated.ResponseID != "" {
			res.ResponseID = frame.ResponseCreated.ResponseID
		} else if res.ResponseID == "" && frame.ResponseID != "" {
			res.ResponseID = frame.ResponseID
		}
		if len(frame.Error) > 0 && string(frame.Error) != "null" {
			return res, fmt.Errorf("stream error: %w", parseAPIError(frame.Error))
		}
		if frame.Success != nil && !*frame.Success {
			return res, fmt.Errorf("stream failed: %w", parseAPIError(frame.Data))
		}
		if len(frame.Choices) == 0 {
			continue
		}
		d := frame.Choices[0].Delta
		if len(d.Error) > 0 && string(d.Error) != "null" {
			return res, fmt.Errorf("stream error: %w", parseAPIError(d.Error))
		}
		if d.Extra != nil && len(d.Extra.LocalMCP) > 0 {
			for srv, calls := range d.Extra.LocalMCP {
				for _, call := range calls {
					res.ToolCalls = append(res.ToolCalls, ToolCall{
						Server: srv,
						Name:   call.ToolName,
						Params: call.Params,
					})
				}
			}
		}
		if d.Content != "" && d.Phase != "local_tool" && onDelta != nil {
			onDelta(d.Phase, d.Content)
		}
	}
	if err := scanner.Err(); err != nil {
		return res, err
	}
	return res, nil
}

func (c *Client) ListChats(page int) ([]ChatSummary, error) {
	if page < 1 {
		page = 1
	}
	code, data, err := c.GetRaw(fmt.Sprintf("/api/v2/chats/?page=%d", page))
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v2/chats/ returned %d: %s", code, string(data))
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	if !env.Success {
		return nil, fmt.Errorf("list chats failed: %w", parseAPIError(env.Data))
	}
	var chats []ChatSummary
	if err := json.Unmarshal(env.Data, &chats); err != nil {
		return nil, err
	}
	return chats, nil
}

func resolveContent(m HistoryMessage) string {
	var s string
	if len(m.RawContent) > 0 && json.Unmarshal(m.RawContent, &s) == nil && s != "" {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.RawContent, &parts) == nil {
		var text []string
		for _, part := range parts {
			if part.Type == "text" && part.Text != "" {
				text = append(text, part.Text)
			}
		}
		if len(text) > 0 {
			return strings.Join(text, "\n")
		}
	}
	var ans, all strings.Builder
	for _, item := range m.ContentList {
		if item.Content == "" {
			continue
		}
		all.WriteString(item.Content)
		if item.Phase == "answer" || item.Phase == "" {
			ans.WriteString(item.Content)
		}
	}
	if ans.Len() > 0 {
		return ans.String()
	}
	return all.String()
}

func (c *Client) GetChat(chatID string) (*ChatDetail, error) {
	code, data, err := c.GetRaw("/api/v2/chats/" + chatID)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v2/chats/%s returned %d: %s", chatID, code, string(data))
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, err
	}
	if !env.Success {
		return nil, fmt.Errorf("get chat failed: %w", parseAPIError(env.Data))
	}

	var detail struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Chat  struct {
			Models  []string `json:"models"`
			History struct {
				CurrentID string                    `json:"currentId"`
				Messages  map[string]HistoryMessage `json:"messages"`
			} `json:"history"`
		} `json:"chat"`
	}
	if err := json.Unmarshal(env.Data, &detail); err != nil {
		return nil, err
	}

	msgs := detail.Chat.History.Messages
	leafID := detail.Chat.History.CurrentID
	if _, ok := msgs[leafID]; leafID == "" || !ok {
		leafID = ""
		parents := make(map[string]bool)
		for _, m := range msgs {
			if m.ParentID != nil {
				parents[*m.ParentID] = true
			}
		}
		var bestTS int64
		for id, m := range msgs {
			if parents[id] || len(m.ChildrenIDs) != 0 {
				continue
			}
			if leafID == "" || m.Timestamp > bestTS || (m.Timestamp == bestTS && id > leafID) {
				bestTS = m.Timestamp
				leafID = id
			}
		}
	}

	var thread []HistoryMessage
	seen := make(map[string]bool)
	cur := leafID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		m, ok := msgs[cur]
		if !ok {
			break
		}
		m.Content = resolveContent(m)
		thread = append(thread, m)
		if m.ParentID == nil {
			break
		}
		cur = *m.ParentID
	}
	for i, j := 0, len(thread)-1; i < j; i, j = i+1, j-1 {
		thread[i], thread[j] = thread[j], thread[i]
	}

	models := detail.Chat.Models
	if len(models) == 0 && len(thread) > 0 {
		models = thread[0].Models
	}

	return &ChatDetail{
		ID:     detail.ID,
		Title:  detail.Title,
		Models: models,
		LeafID: leafID,
		Thread: thread,
	}, nil
}
