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

// A client that compacts (or rewrites) its transcript no longer extends what
// the owned Discovery Engine session holds. Re-sending the full transcript into
// that session duplicates its history and can push it over the tenant's budget,
// which Discovery Engine answers with FAILED_PRECONDITION ("Precondition check
// failed.") — and every later turn fails the same way. The turn must instead
// start over in a fresh session, carrying the full transcript once.
func TestCompactedTranscriptStartsFreshSessionInsteadOfResendingIntoOldOne(t *testing.T) {
	var (
		mu             sync.Mutex
		creates        int
		streamSessions []string
		streamQueries  []string
	)

	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			mu.Lock()
			creates++
			n := creates
			mu.Unlock()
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
		mu.Lock()
		streamSessions = append(streamSessions, sess)
		streamQueries = append(streamQueries, query)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ack"}}}]}}}`))
	})

	app, _ := newDirectEnterpriseTestApp(t, upstream)
	handler := app.Handler()

	bigContext := strings.Repeat("LARGE_REPO_FILE_LINE_0123456789\n", 1500) // ~48 KB
	msgs := []map[string]any{
		{"role": "system", "content": "You are a coding assistant."},
		{"role": "user", "content": "Here is the file:\n" + bigContext},
	}

	sendTurn := func(messages []map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"model":           "gemini-4-neon",
			"stream":          false,
			"conversation_id": "workbuddy-chat-compaction",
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

	// Turn 1: full transcript opens sessions/1.
	sendTurn(msgs)

	// Turn 2: appended turn is delta-encoded against sessions/1.
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "ack"},
		map[string]any{"role": "user", "content": "Summarize in one sentence."},
	)
	sendTurn(msgs)

	// Turn 3: history was compacted — shorter transcript, new leading prefix.
	compacted := []map[string]any{
		{"role": "system", "content": "You are a coding assistant. Summary of earlier work: file reviewed."},
		{"role": "user", "content": "Fresh question after compaction."},
	}
	sendTurn(compacted)

	// Turn 4: appended turn is delta-encoded against the fresh sessions/2.
	compacted = append(compacted,
		map[string]any{"role": "assistant", "content": "ack"},
		map[string]any{"role": "user", "content": "Follow up after compaction."},
	)
	sendTurn(compacted)

	mu.Lock()
	defer mu.Unlock()

	if len(streamQueries) != 4 {
		t.Fatalf("expected 4 streamAssist calls (T1, T2 delta, T3 fresh session, T4 delta), got %d", len(streamQueries))
	}
	if !strings.HasSuffix(streamSessions[0], "sessions/1") {
		t.Errorf("turn 1 session = %q, want sessions/1", streamSessions[0])
	}
	if !strings.HasSuffix(streamSessions[1], "sessions/1") {
		t.Errorf("turn 2 session = %q, want sessions/1 (delta)", streamSessions[1])
	}
	if len(streamQueries[1]) > 2000 || strings.Contains(streamQueries[1], "LARGE_REPO_FILE_LINE") {
		t.Errorf("turn 2 must be a compact delta, got %d chars", len(streamQueries[1]))
	}
	if !strings.HasSuffix(streamSessions[2], "sessions/2") {
		t.Errorf("turn 3 session = %q, want a fresh sessions/2 after compaction (not the stale sessions/1)", streamSessions[2])
	}
	if !strings.Contains(streamQueries[2], "Fresh question after compaction.") {
		q := streamQueries[2]
		if len(q) > 200 {
			q = q[:200]
		}
		t.Errorf("turn 3 must carry the compacted transcript inline, got %q", q)
	}
	if !strings.HasSuffix(streamSessions[3], "sessions/2") {
		t.Errorf("turn 4 session = %q, want sessions/2 (delta on the fresh session)", streamSessions[3])
	}
	if len(streamQueries[3]) > 2000 || strings.Contains(streamQueries[3], "Summary of earlier work") {
		t.Errorf("turn 4 must be a compact delta against sessions/2, got %d chars", len(streamQueries[3]))
	}
	if creates != 2 {
		t.Errorf("widgetCreateSession called %d times, want 2 (sessions/1 + fresh sessions/2)", creates)
	}
}
