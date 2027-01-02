package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeEnterpriseUpstream records which session each streamAssist call used and
// the query text it carried.
type fakeEnterpriseUpstream struct {
	mu       sync.Mutex
	creates  int
	sessions []string
	queries  []string
}

func (f *fakeEnterpriseUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "widgetCreateSession") {
		f.mu.Lock()
		f.creates++
		n := f.creates
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"createSessionResponse":{"session":{"name":"collections/c/engines/e/sessions/%d"}}}`, n)))
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	sReq, _ := payload["streamAssistRequest"].(map[string]any)
	sess, _ := sReq["session"].(string)
	query := ""
	if q, ok := sReq["query"].(map[string]any); ok {
		if parts, ok := q["parts"].([]any); ok && len(parts) > 0 {
			if p0, ok := parts[0].(map[string]any); ok {
				query, _ = p0["text"].(string)
			}
		}
	}
	f.mu.Lock()
	f.sessions = append(f.sessions, sess)
	f.queries = append(f.queries, query)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ack"}}}]}}}`))
}

func sendEnterpriseTurn(t *testing.T, handler http.Handler, convID string, messages []map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"model":           "gemini-4-neon",
		"stream":          false,
		"conversation_id": convID,
		"messages":        messages,
	})
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat turn failed (%d): %s", rec.Code, rec.Body.String())
	}
}

// WorkBuddy rewrites an early message mid-chat (e.g. the injected memory block
// in the first user message changes) while the transcript keeps growing. The
// session still holds everything, so the turn must stay on it and send only the
// new messages instead of re-sending the whole transcript to a fresh session.
func TestRewrittenEarlyMessageReusesSessionAndSendsOnlyNewMessages(t *testing.T) {
	up := &fakeEnterpriseUpstream{}
	app, _ := newDirectEnterpriseTestApp(t, up)
	handler := app.Handler()

	bigContext := strings.Repeat("LARGE_REPO_FILE_LINE_0123456789\n", 1500) // ~48 KB
	msgs := []map[string]any{
		{"role": "system", "content": "You are a coding assistant."},
		{"role": "user", "content": "<user_memory>v1</user_memory>\nHere is the file:\n" + bigContext},
	}
	sendEnterpriseTurn(t, handler, "wb-rewrite", msgs) // T1: full -> sessions/1

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "ack"},
		map[string]any{"role": "user", "content": "Step two please."},
	)
	sendEnterpriseTurn(t, handler, "wb-rewrite", msgs) // T2: delta on sessions/1

	// T3: the first user message is rewritten (memory v2) and a new turn is appended.
	msgs[1] = map[string]any{"role": "user", "content": "<user_memory>v2 CHANGED</user_memory>\nHere is the file:\n" + bigContext}
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "ack"},
		map[string]any{"role": "user", "content": "Step three after rewrite."},
	)
	sendEnterpriseTurn(t, handler, "wb-rewrite", msgs)

	// T4: normal append continues as a delta on the same session.
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "ack"},
		map[string]any{"role": "user", "content": "Step four."},
	)
	sendEnterpriseTurn(t, handler, "wb-rewrite", msgs)

	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.queries) != 4 {
		t.Fatalf("expected 4 streamAssist calls, got %d", len(up.queries))
	}
	for i, s := range up.sessions {
		if !strings.HasSuffix(s, "sessions/1") {
			t.Errorf("turn %d used %q, want sessions/1 (no fresh session after a rewrite)", i+1, s)
		}
	}
	if up.creates != 1 {
		t.Errorf("widgetCreateSession called %d times, want 1", up.creates)
	}
	if !strings.Contains(up.queries[2], "Step three after rewrite.") || strings.Contains(up.queries[2], "LARGE_REPO_FILE_LINE") || len(up.queries[2]) > 2000 {
		t.Errorf("turn 3 must be a small delta with only the new message, got %d chars", len(up.queries[2]))
	}
	if !strings.Contains(up.queries[3], "Step four.") || len(up.queries[3]) > 2000 {
		t.Errorf("turn 4 must be a small delta, got %d chars", len(up.queries[3]))
	}
}

// With reuse disabled the previous behaviour (fresh session) is kept.
func TestRewriteReuseCanBeDisabled(t *testing.T) {
	up := &fakeEnterpriseUpstream{}
	app, _ := newDirectEnterpriseTestApp(t, up)
	app.Cfg.EnterpriseReuseOnRewrite = false
	handler := app.Handler()

	msgs := []map[string]any{
		{"role": "system", "content": "You are a coding assistant."},
		{"role": "user", "content": "memory v1. task"},
		{"role": "assistant", "content": "ack"},
		{"role": "user", "content": "two"},
	}
	sendEnterpriseTurn(t, handler, "wb-noreuse", msgs)
	msgs[1] = map[string]any{"role": "user", "content": "memory v2. task"}
	msgs = append(msgs, map[string]any{"role": "assistant", "content": "ack"}, map[string]any{"role": "user", "content": "three"})
	sendEnterpriseTurn(t, handler, "wb-noreuse", msgs)

	up.mu.Lock()
	defer up.mu.Unlock()
	if up.creates != 2 || !strings.HasSuffix(up.sessions[1], "sessions/2") {
		t.Fatalf("with reuse disabled a rewrite must open a fresh session (creates=%d, sessions=%v)", up.creates, up.sessions)
	}
}

// A conversation the gateway has no session for (new chat, gateway restart, or
// a rewrite with no surviving anchor) is opened with a bounded prompt: head,
// digest of the omitted middle and the recent messages, not the whole history.
func TestFreshSessionPromptIsBounded(t *testing.T) {
	up := &fakeEnterpriseUpstream{}
	app, _ := newDirectEnterpriseTestApp(t, up)
	const limit = 40000
	app.Cfg.EnterpriseFreshSessionMaxChars = limit
	app.Cfg.EnterpriseAttachLargePrompt = false
	handler := app.Handler()

	msgs := []map[string]any{
		{"role": "system", "content": "You are a coding assistant."},
		{"role": "user", "content": "ORIGINAL TASK: fix the build."},
	}
	for i := 0; i < 120; i++ {
		id := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			map[string]any{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
				"id": id, "type": "function",
				"function": map[string]any{"name": "Read", "arguments": fmt.Sprintf(`{"file_path":"src/f%d.go"}`, i)},
			}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": fmt.Sprintf("contents of f%d ", i) + strings.Repeat("y", 1500)},
		)
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": "LATEST: now run go test."})
	sendEnterpriseTurn(t, handler, "wb-bounded", msgs)

	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.queries) != 1 {
		t.Fatalf("expected 1 streamAssist call, got %d", len(up.queries))
	}
	q := up.queries[0]
	if len(q) > limit+2000 {
		t.Errorf("fresh-session prompt = %d chars, want about <= %d", len(q), limit)
	}
	for _, want := range []string{"ORIGINAL TASK", "LATEST: now run go test.", "Gateway note", "- Read file_path=src/f0.go", "contents of f119 "} {
		if !strings.Contains(q, want) {
			t.Errorf("fresh-session prompt missing %q", want)
		}
	}
	if strings.Contains(q, "contents of f0 ") {
		t.Error("oldest tool output should be replaced by its digest line")
	}
}
