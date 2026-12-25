package proxy

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

type ControlHandler interface {
	HandleSleep(goalID, spec, reason string) (wakeAt string, err error)
	HandleWake(goalID, message string) error
	HandleDone(goalID, summary string) error
	HandleStatus(goalID string) (map[string]any, error)
}

type ProviderKeyFunc func(provider string) (string, bool)
type UsageFunc func(goalID string, reqs, inTok, outTok int64)

type GoalAuth struct {
	GoalID string
	Active bool
}

type Proxy struct {
	mu       sync.RWMutex
	byToken  map[string]*GoalAuth
	byGoal   map[string]string
	getKey   ProviderKeyFunc
	control  ControlHandler
	onUsage  UsageFunc
	upstreams map[string]*url.URL
	transport http.RoundTripper
}

func New(getKey ProviderKeyFunc, control ControlHandler, onUsage UsageFunc) *Proxy {
	mustURL := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			panic(err)
		}
		return u
	}
	return &Proxy{
		byToken: make(map[string]*GoalAuth),
		byGoal:  make(map[string]string),
		getKey:  getKey,
		control: control,
		onUsage: onUsage,
		upstreams: map[string]*url.URL{
			"opencode":  mustURL("https://opencode.ai"),
			"openai":    mustURL("https://api.openai.com"),
			"anthropic": mustURL("https://api.anthropic.com"),
			"google":    mustURL("https://generativelanguage.googleapis.com"),
		},
		transport: http.DefaultTransport,
	}
}

func (p *Proxy) SetUpstream(provider, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.upstreams[provider] = u
	p.mu.Unlock()
	return nil
}

func (p *Proxy) Register(goalID, token string) {
	p.mu.Lock()
	if old, ok := p.byGoal[goalID]; ok {
		delete(p.byToken, old)
	}
	p.byGoal[goalID] = token
	p.byToken[token] = &GoalAuth{GoalID: goalID, Active: true}
	p.mu.Unlock()
}

func (p *Proxy) SetActive(goalID string, active bool) {
	p.mu.Lock()
	if tok, ok := p.byGoal[goalID]; ok {
		if ga, exists := p.byToken[tok]; exists {
			ga.Active = active
		}
	}
	p.mu.Unlock()
}

func (p *Proxy) Revoke(goalID string) {
	p.mu.Lock()
	if tok, ok := p.byGoal[goalID]; ok {
		delete(p.byToken, tok)
		delete(p.byGoal, goalID)
	}
	p.mu.Unlock()
}

func (p *Proxy) Token(goalID string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.byGoal[goalID]
}

func (p *Proxy) lookupToken(token string) (string, bool, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for t, ga := range p.byToken {
		if len(t) == len(token) && subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1 {
			return ga.GoalID, ga.Active, true
		}
	}
	return "", false, false
}

func extractToken(r *http.Request) string {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if v := strings.TrimSpace(r.Header.Get("x-api-key")); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("x-goog-api-key")); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.URL.Query().Get("key")); v != "" {
		return v
	}
	return ""
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tok := extractToken(r)
	if tok == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	goalID, active, ok := p.lookupToken(tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_goalctl/") {
		p.serveControl(w, r, goalID)
		return
	}
	if !active {
		http.Error(w, "goal paused", http.StatusForbidden)
		return
	}
	route, allowed := matchRoute(r.URL.Path)
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	apiKey, exists := p.getKey(route.provider)
	if !exists || apiKey == "" {
		http.Error(w, "provider key not configured", http.StatusBadGateway)
		return
	}
	p.mu.RLock()
	upstream := p.upstreams[route.provider]
	p.mu.RUnlock()
	if upstream == nil {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}

	var used atomic.Bool
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     p.transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)
			pr.Out.URL.Path = joinPath(upstream.Path, route.targetPath)
			q := pr.Out.URL.Query()
			q.Del("key")
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Host = upstream.Host
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("x-api-key")
			pr.Out.Header.Del("x-goog-api-key")
			switch route.authStyle {
			case "bearer":
				pr.Out.Header.Set("Authorization", "Bearer "+apiKey)
			case "anthropic":
				pr.Out.Header.Set("x-api-key", apiKey)
			case "google":
				pr.Out.Header.Set("x-goog-api-key", apiKey)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			for k := range resp.Header {
				lk := strings.ToLower(k)
				if strings.HasPrefix(lk, "x-org") || strings.HasPrefix(lk, "x-user") || lk == "openai-organization" || lk == "openai-project" {
					resp.Header.Del(k)
				}
			}
			if p.onUsage != nil && used.CompareAndSwap(false, true) {
				resp.Body = newUsageReader(resp.Body, func(inTok, outTok int64) {
					p.onUsage(goalID, 1, inTok, outTok)
				})
			}
			return nil
		},
	}
	rp.ServeHTTP(w, r)
}

func (p *Proxy) serveControl(w http.ResponseWriter, r *http.Request, goalID string) {
	if p.control == nil {
		http.Error(w, "control unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/_goalctl/sleep":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Spec   string `json:"spec"`
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		wakeAt, err := p.control.HandleSleep(goalID, req.Spec, req.Reason)
		if err != nil {
			writeJSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(http.StatusOK, map[string]string{"status": "sleeping", "wake_at": wakeAt})
	case "/_goalctl/wake":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
		if err := p.control.HandleWake(goalID, req.Message); err != nil {
			writeJSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(http.StatusOK, map[string]string{"status": "woken"})
	case "/_goalctl/done":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Summary string `json:"summary"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
		if err := p.control.HandleDone(goalID, req.Summary); err != nil {
			writeJSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(http.StatusOK, map[string]string{"status": "done"})
	case "/_goalctl/status":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st, err := p.control.HandleStatus(goalID)
		if err != nil {
			writeJSON(http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(http.StatusOK, st)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

type matchedRoute struct {
	provider   string
	targetPath string
	authStyle  string
}

var (
	openAIAllowed = map[string]bool{
		"/chat/completions": true,
		"/responses":        true,
		"/embeddings":       true,
		"/models":           true,
	}
	anthropicAllowed = map[string]bool{
		"/messages":              true,
		"/messages/count_tokens": true,
	}
)

func matchRoute(path string) (matchedRoute, bool) {
	if strings.Contains(path, "..") {
		return matchedRoute{}, false
	}
	switch {
	case strings.HasPrefix(path, "/opencode/openai/v1/"):
		sub := strings.TrimPrefix(path, "/opencode/openai/v1")
		if openAIAllowed[sub] {
			return matchedRoute{provider: "opencode", targetPath: "/inference/openai/v1" + sub, authStyle: "bearer"}, true
		}
	case strings.HasPrefix(path, "/opencode/anthropic/v1/"):
		sub := strings.TrimPrefix(path, "/opencode/anthropic/v1")
		if anthropicAllowed[sub] {
			return matchedRoute{provider: "opencode", targetPath: "/inference/anthropic/v1" + sub, authStyle: "bearer"}, true
		}
	case strings.HasPrefix(path, "/opencode/google/v1beta/models/"):
		sub := strings.TrimPrefix(path, "/opencode/google/v1beta/models/")
		if sub != "" {
			return matchedRoute{provider: "opencode", targetPath: "/inference/google/v1beta/models/" + sub, authStyle: "bearer"}, true
		}
	case strings.HasPrefix(path, "/opencode/go/"):
		sub := strings.TrimPrefix(path, "/opencode/go/")
		if sub != "" {
			return matchedRoute{provider: "opencode", targetPath: "/inference/go/" + sub, authStyle: "bearer"}, true
		}
	case strings.HasPrefix(path, "/openai/v1/"):
		sub := strings.TrimPrefix(path, "/openai/v1")
		if openAIAllowed[sub] {
			return matchedRoute{provider: "openai", targetPath: "/v1" + sub, authStyle: "bearer"}, true
		}
	case strings.HasPrefix(path, "/anthropic/v1/"):
		sub := strings.TrimPrefix(path, "/anthropic/v1")
		if anthropicAllowed[sub] {
			return matchedRoute{provider: "anthropic", targetPath: "/v1" + sub, authStyle: "anthropic"}, true
		}
	case strings.HasPrefix(path, "/google/v1beta/models/"):
		sub := strings.TrimPrefix(path, "/google/v1beta/models/")
		if sub != "" {
			return matchedRoute{provider: "google", targetPath: "/v1beta/models/" + sub, authStyle: "google"}, true
		}
	}
	return matchedRoute{}, false
}

func joinPath(base, target string) string {
	b := strings.TrimSuffix(base, "/")
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	return b + target
}

var (
	reInputTokens  = regexp.MustCompile(`"(?:input_tokens|prompt_tokens|promptTokenCount)"\s*:\s*(\d+)`)
	reOutputTokens = regexp.MustCompile(`"(?:output_tokens|completion_tokens|candidatesTokenCount)"\s*:\s*(\d+)`)
)

type usageReader struct {
	rc     io.ReadCloser
	onDone func(inTok, outTok int64)
	tail   []byte
	inTok  int64
	outTok int64
	closed bool
}

func newUsageReader(rc io.ReadCloser, onDone func(inTok, outTok int64)) *usageReader {
	return &usageReader{rc: rc, onDone: onDone}
}

func (u *usageReader) Read(p []byte) (int, error) {
	n, err := u.rc.Read(p)
	if n > 0 {
		u.scan(p[:n])
	}
	return n, err
}

func (u *usageReader) scan(chunk []byte) {
	combined := make([]byte, 0, len(u.tail)+len(chunk))
	combined = append(combined, u.tail...)
	combined = append(combined, chunk...)
	if bytes.IndexByte(combined, '"') >= 0 {
		for _, m := range reInputTokens.FindAllSubmatch(combined, -1) {
			if v := parseInt64(m[1]); v > u.inTok {
				u.inTok = v
			}
		}
		for _, m := range reOutputTokens.FindAllSubmatch(combined, -1) {
			if v := parseInt64(m[1]); v > u.outTok {
				u.outTok = v
			}
		}
	}
	const keep = 96
	if len(combined) > keep {
		u.tail = append(u.tail[:0], combined[len(combined)-keep:]...)
	} else {
		u.tail = append(u.tail[:0], combined...)
	}
}

func (u *usageReader) Close() error {
	if !u.closed {
		u.closed = true
		if u.onDone != nil {
			u.onDone(u.inTok, u.outTok)
		}
	}
	return u.rc.Close()
}

func parseInt64(b []byte) int64 {
	var n int64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int64(c-'0')
	}
	return n
}
