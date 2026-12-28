package awsquick

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ikhsan3adi/gemini-web2api/internal/config"
)

func TestDisabledWhenNoURL(t *testing.T) {
	if p := New(config.Config{}); p != nil {
		t.Fatal("expected nil proxy when aws_quick_proxy_url is empty")
	}
	if p := New(config.Config{AWSQuickProxyURL: "  "}); p != nil {
		t.Fatal("expected nil proxy for blank url")
	}
}

func TestMatchAndPrefix(t *testing.T) {
	cfg := config.Config{AWSQuickProxyURL: "http://127.0.0.1:3426/v1/"}
	p := New(cfg)
	if p == nil || !p.Enabled() {
		t.Fatal("expected enabled proxy")
	}
	if p.URL != "http://127.0.0.1:3426/v1" {
		t.Fatalf("unexpected normalized url: %q", p.URL)
	}
	if up, ok := p.Match("aws-quick/smart"); !ok || up != "smart" {
		t.Fatalf("Match(aws-quick/smart) = %q, %v", up, ok)
	}
	if _, ok := p.Match("gemini-4-neon"); ok {
		t.Fatal("Gemini model should not match")
	}
	if _, ok := p.Match(""); ok {
		t.Fatal("empty model should not match")
	}
	if p.Prefixed("fast") != "aws-quick/fast" {
		t.Fatalf("unexpected prefixed id: %q", p.Prefixed("fast"))
	}
}

func TestForwardChatStreamsAndRewritesModel(t *testing.T) {
	var gotModel, gotAuth string
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		gotModel, _ = m["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer sidecar.Close()

	cfg := config.Config{
		AWSQuickProxyURL:   sidecar.URL + "/v1",
		AWSQuickProxyToken: "secret",
	}
	p := New(cfg)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"aws-quick/smart","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	rec := httptest.NewRecorder()
	upstream, ok := p.Match("aws-quick/smart")
	if !ok {
		t.Fatal("expected match")
	}
	p.ForwardChat(rec, req, []byte(`{"model":"aws-quick/smart","messages":[{"role":"user","content":"hi"}],"stream":true}`), upstream)

	if gotModel != "smart" {
		t.Fatalf("model not rewritten: %q", gotModel)
	}
	if gotAuth != "Bearer secret" {
		t.Fatalf("token not forwarded: %q", gotAuth)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("stream not passed through: %q", rec.Body.String())
	}
	if rec.Header().Get("X-AWS-Quick-Upstream") != "smart" {
		t.Fatalf("missing upstream header: %v", rec.Header())
	}
}

func TestModelsConfiguredAndDiscovered(t *testing.T) {
	cfg := config.Config{
		AWSQuickProxyURL: "http://127.0.0.1:3426/v1",
		AWSQuickModels:   []string{"aws-quick/fast", "aws-quick/smart"},
	}
	p := New(cfg)
	models := p.Models()
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(models))
	}
	if models[0]["id"] != "aws-quick/fast" {
		t.Fatalf("unexpected first model: %v", models[0]["id"])
	}
	if !p.HasModel("aws-quick/smart") || p.HasModel("aws-quick/advanced") {
		t.Fatal("HasModel mismatch")
	}
}

func TestForwardChatUnreachable(t *testing.T) {
	p := New(config.Config{AWSQuickProxyURL: "http://127.0.0.1:1/v1"})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()
	p.ForwardChat(rec, req, []byte(`{"model":"aws-quick/fast"}`), "fast")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
}
