package qwen

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xCaptaiN09/wen/internal/config"
)

type testTransport func(*http.Request) (*http.Response, error)

func (fn testTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func fixtureClient(fn testTransport) *Client {
	httpClient := &http.Client{Transport: fn}
	return &Client{http: httpClient, streamHTTP: httpClient, version: "test", session: &config.Session{Token: "test"}}
}

func fixtureResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestCreateChatUnauthorized(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"HTTP rejection", http.StatusUnauthorized, "unauthorized"},
		{"API rejection", http.StatusOK, `{"success":false,"data":{"code":"unauthorized","message":"401 Unauthorized"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := fixtureClient(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPost || req.URL.Path != "/api/v2/chats/new" {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
				}
				return fixtureResponse(test.status, "application/json", test.body), nil
			})
			if _, err := c.CreateChat("test"); err == nil || !strings.Contains(err.Error(), "wen login") {
				t.Fatalf("expected sign-in guidance, got %v", err)
			}
		})
	}
}

func TestGetChatRestoresActiveBranch(t *testing.T) {
	c := fixtureClient(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/chats/example" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		return fixtureResponse(http.StatusOK, "application/json", `{
			"success":true,"data":{"id":"example","title":"Fixture","chat":{"models":["test"],"history":{
				"currentId":"answer",
				"messages":{
					"question":{"role":"user","content":[{"type":"text","text":"first message"},{"type":"image_url","image_url":{"url":"example"}}]},
					"call":{"id":"call","role":"assistant","parentId":"question","content_list":[{"phase":"think","content":"thinking"},{"phase":"answer","content":"Checking."}]},
					"tool":{"id":"tool","role":"function","parentId":"call","content":[{"list_dir":"tool output"}]},
					"answer":{"role":"assistant","parentId":"tool","content":"finished","timestamp":3},
					"alternative":{"id":"alternative","role":"assistant","parentId":"question","content":"edited branch","timestamp":8}
				}
			}}}
		}`), nil
	})
	detail, err := c.GetChat("example")
	if err != nil {
		t.Fatal(err)
	}
	if detail.LeafID != "answer" || len(detail.Thread) != 4 {
		t.Fatalf("wrong branch: leaf %q, %d messages", detail.LeafID, len(detail.Thread))
	}
	for i, want := range []string{"first message", "Checking.", "", "finished"} {
		if got := detail.Thread[i].Content; got != want {
			t.Errorf("message %d = %q, want %q", i+1, got, want)
		}
	}
}
