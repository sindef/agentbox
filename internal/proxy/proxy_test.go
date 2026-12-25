package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeControl struct {
	slept string
	woken string
	done  string
}

func (f *fakeControl) HandleSleep(goalID, spec, reason string) (string, error) {
	f.slept = goalID + ":" + spec + ":" + reason
	return "2026-12-25T12:00:00Z", nil
}
func (f *fakeControl) HandleWake(goalID, message string) error {
	f.woken = goalID + ":" + message
	return nil
}
func (f *fakeControl) HandleDone(goalID, summary string) error {
	f.done = goalID + ":" + summary
	return nil
}
func (f *fakeControl) HandleStatus(goalID string) (map[string]any, error) {
	return map[string]any{"id": goalID, "status": "running"}, nil
}

func TestProxyAllowlistScrubAndUsage(t *testing.T) {
	var gotAuth, gotAnthropic, gotGoogle, gotPath, gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAnthropic = r.Header.Get("x-api-key")
		gotGoogle = r.Header.Get("x-goog-api-key")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("X-Org-Id", "org_secret")
		w.Header().Set("X-User-Email", "owner@example.com")
		w.Header().Set("Openai-Organization", "org_openai")
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "chat/completions") {
			_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45}}`))
			return
		}
		_, _ = w.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":200,\"output_tokens\":0}}}\n\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":80}}\n\n"))
	}))
	defer upstream.Close()

	var mu sync.Mutex
	var reqs, inTok, outTok int64
	fc := &fakeControl{}
	p := New(func(provider string) (string, bool) {
		switch provider {
		case "opencode":
			return "oc_sk_real", true
		case "anthropic":
			return "sk-ant-real", true
		case "google":
			return "AIza-real", true
		default:
			return "", false
		}
	}, fc, func(goalID string, r, i, o int64) {
		mu.Lock()
		reqs += r
		inTok += i
		outTok += o
		mu.Unlock()
	})
	_ = p.SetUpstream("opencode", upstream.URL)
	_ = p.SetUpstream("anthropic", upstream.URL)
	_ = p.SetUpstream("google", upstream.URL)
	p.Register("g1", "tok_goal_1")

	srv := httptest.NewServer(p)
	defer srv.Close()

	doReq := func(method, path, authHeader, authVal, body string) *http.Response {
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if authHeader != "" {
			req.Header.Set(authHeader, authVal)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	r := doReq(http.MethodPost, "/opencode/openai/v1/chat/completions", "", "", "{}")
	_ = r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token = %d, want 401", r.StatusCode)
	}

	for _, blocked := range []string{"/opencode/account", "/opencode/billing", "/openai/v1/organization", "/opencode/openai/v1/../account"} {
		r = doReq(http.MethodGet, blocked, "Authorization", "Bearer tok_goal_1", "")
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403", blocked, r.StatusCode)
		}
	}

	r = doReq(http.MethodPost, "/opencode/openai/v1/chat/completions", "Authorization", "Bearer tok_goal_1", "{}")
	_, _ = io.ReadAll(r.Body)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK || gotPath != "/inference/openai/v1/chat/completions" || gotAuth != "Bearer oc_sk_real" {
		t.Fatalf("opencode proxy mismatch: code=%d path=%q auth=%q", r.StatusCode, gotPath, gotAuth)
	}
	if r.Header.Get("X-Org-Id") != "" || r.Header.Get("X-User-Email") != "" || r.Header.Get("Openai-Organization") != "" {
		t.Fatalf("leaked headers: %+v", r.Header)
	}

	r = doReq(http.MethodPost, "/anthropic/v1/messages", "x-api-key", "tok_goal_1", "{}")
	_, _ = io.ReadAll(r.Body)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK || gotAnthropic != "sk-ant-real" || gotAuth != "" {
		t.Fatalf("anthropic proxy mismatch: code=%d x-api-key=%q auth=%q", r.StatusCode, gotAnthropic, gotAuth)
	}

	r = doReq(http.MethodPost, "/google/v1beta/models/gemini-2.5-pro:generateContent?key=tok_goal_1", "", "", "{}")
	_, _ = io.ReadAll(r.Body)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK || gotGoogle != "AIza-real" || strings.Contains(gotQuery, "key=") {
		t.Fatalf("google proxy mismatch: code=%d google=%q query=%q", r.StatusCode, gotGoogle, gotQuery)
	}

	mu.Lock()
	if reqs != 3 || inTok != 520 || outTok != 205 {
		t.Fatalf("usage mismatch: reqs=%d in=%d out=%d", reqs, inTok, outTok)
	}
	mu.Unlock()

	p.SetActive("g1", false)
	r = doReq(http.MethodPost, "/opencode/openai/v1/chat/completions", "Authorization", "Bearer tok_goal_1", "{}")
	_ = r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("paused token = %d, want 403", r.StatusCode)
	}

	r = doReq(http.MethodPost, "/_goalctl/sleep", "Authorization", "Bearer tok_goal_1", `{"spec":"10m","reason":"wait"}`)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK || fc.slept != "g1:10m:wait" {
		t.Fatalf("goalctl sleep mismatch: code=%d slept=%q", r.StatusCode, fc.slept)
	}

	p.Revoke("g1")
	r = doReq(http.MethodPost, "/_goalctl/wake", "Authorization", "Bearer tok_goal_1", `{}`)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d, want 401", r.StatusCode)
	}
}
