// Package awsquick routes OpenAI-compatible requests for Amazon Quick (Claude)
// models to a standalone magpie-aws-quick sidecar proxy (bin/serve.mjs).
//
// The sidecar speaks the AWS Quick WebSocket / event-stream protocol, OAuth
// login, thread reuse and tool bridging. Rather than reimplementing that
// protocol in Go, this gateway forwards any model id carrying the configured
// prefix to the sidecar's /v1/chat/completions endpoint and streams the SSE
// response back verbatim. This keeps one unified OpenAI-compatible endpoint
// and one config while reusing the upstream plugin's maintained protocol code.
package awsquick

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ikhsan3adi/gemini-web2api/internal/config"
)

// defaultModels are the four Amazon Quick agent_mode tiers exposed by
// magpie-aws-quick when the sidecar's /v1/models cannot be reached.
var defaultModels = []string{"fast", "balanced", "smart", "advanced"}

type Proxy struct {
	URL    string // sidecar base URL, e.g. http://127.0.0.1:3426/v1
	Token  string // optional PROXY_TOKEN sent as Bearer
	Prefix string // model id prefix, e.g. "aws-quick/"
	Client *http.Client

	mu           sync.Mutex
	fixedModels  []string // configured model ids (without prefix), if any
	models       []string // cached discovered model ids (without prefix)
	fetched      time.Time
}

// New returns nil when the integration is disabled (no proxy URL configured).
func New(cfg config.Config) *Proxy {
	url := strings.TrimRight(strings.TrimSpace(cfg.AWSQuickProxyURL), "/")
	if url == "" {
		return nil
	}
	prefix := cfg.AWSQuickModelPrefix
	if prefix == "" {
		prefix = "aws-quick/"
	}
	var fixed []string
	for _, m := range cfg.AWSQuickModels {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		fixed = append(fixed, strings.TrimPrefix(m, prefix))
	}
	return &Proxy{
		URL:         url,
		Token:       cfg.AWSQuickProxyToken,
		Prefix:      prefix,
		fixedModels: fixed,
		Client:      &http.Client{Timeout: 0}, // streaming; per-request context controls lifetime
	}
}

// Enabled reports whether the sidecar integration is active.
func (p *Proxy) Enabled() bool { return p != nil && p.URL != "" }

// Match reports whether model carries this proxy's prefix and returns the
// upstream model id with the prefix stripped.
func (p *Proxy) Match(model string) (string, bool) {
	if !p.Enabled() || model == "" {
		return "", false
	}
	if !strings.HasPrefix(model, p.Prefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(model, p.Prefix)), true
}

// Prefixed returns the full client-facing model id for a sidecar model.
func (p *Proxy) Prefixed(model string) string { return p.Prefix + model }

// Models lists the client-facing (prefixed) model descriptors for GET /v1/models.
func (p *Proxy) Models() []map[string]any {
	if !p.Enabled() {
		return nil
	}
	names := p.knownModels()
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		id := p.Prefixed(name)
		out = append(out, map[string]any{
			"id":                id,
			"object":            "model",
			"created":           1700000000,
			"owned_by":          "amazon-quick",
			"description":       "Amazon Quick (Claude) via magpie-aws-quick sidecar; tier=" + name,
			"context_window":    200000,
			"max_output_tokens": 65536,
			"capabilities": map[string]any{
				"streaming":   true,
				"tools":       true,
				"connectors":  false,
				"mcp":         true,
				"vision":      true,
				"attachments": false,
				"json_mode":   true,
			},
		})
	}
	return out
}

// HasModel reports whether id is one of the advertised sidecar models.
func (p *Proxy) HasModel(id string) bool {
	if !p.Enabled() {
		return false
	}
	upstream, ok := p.Match(id)
	if !ok {
		return false
	}
	for _, m := range p.knownModels() {
		if m == upstream {
			return true
		}
	}
	return false
}

// knownModels resolves the upstream model list: static config first, then a
// cached discovery from the sidecar, then the four default Quick tiers.
func (p *Proxy) knownModels() []string {
	if len(p.fixedModels) > 0 {
		return p.fixedModels
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.fetched) < 5*time.Minute && len(p.models) > 0 {
		return p.models
	}
	discovered := p.discoverModels()
	if len(discovered) > 0 {
		p.models = discovered
		p.fetched = time.Now()
		return p.models
	}
	return defaultModels
}

// discoverModels asks the sidecar's /v1/models for its advertised tiers.
func (p *Proxy) discoverModels() []string {
	req, err := http.NewRequest(http.MethodGet, p.URL+"/models", nil)
	if err != nil {
		return nil
	}
	if p.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.Token)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list.Data))
	for _, d := range list.Data {
		if id := strings.TrimSpace(d.ID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// ForwardChat streams a chat/completions request to the sidecar, rewriting the
// model id to the upstream name and copying the status, headers and body back.
// bodyBytes is the original request body; req's context is honored so client
// disconnects cancel the upstream stream.
func (p *Proxy) ForwardChat(w http.ResponseWriter, r *http.Request, bodyBytes []byte, upstreamModel string) {
	var payload map[string]any
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	payload["model"] = upstreamModel
	rewritten, err := json.Marshal(payload)
	if err != nil {
		writeProxyError(w, http.StatusInternalServerError, "failed to rewrite request")
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, p.URL+"/chat/completions", bytes.NewReader(rewritten))
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, err.Error())
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Accept", "text/event-stream")
	if p.Token != "" {
		upReq.Header.Set("Authorization", "Bearer "+p.Token)
	}
	if sk := r.Header.Get("x-magpie-session"); sk != "" {
		upReq.Header.Set("x-magpie-session", sk)
	}
	if scope := r.Header.Get("x-quick-scope"); scope != "" {
		upReq.Header.Set("x-quick-scope", scope)
	}

	resp, err := p.Client.Do(upReq)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, fmt.Sprintf("aws-quick sidecar unreachable: %v", err))
		return
	}
	defer resp.Body.Close()

	for _, key := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
		if v := resp.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	w.Header().Set("X-AWS-Quick-Upstream", upstreamModel)
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if readErr != io.EOF && !strings.Contains(readErr.Error(), "context canceled") {
				// Stream already started; cannot change status. Log via header only.
			}
			return
		}
	}
}

func writeProxyError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "upstream_error",
		},
	})
}
