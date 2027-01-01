package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The tenant dropped a session it handed out earlier:
//
//	HTTP 404 Session with name "projects/…/sessions/10740851950609687161"
//	does not exist.
//
// That must not fail the turn, and the dead id must not be reused.
func TestStaleSessionIsDroppedAndRequestRetried(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	creates := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			mu.Lock()
			creates++
			n := creates
			mu.Unlock()
			_, _ = w.Write([]byte(`{"createSessionResponse":{"session":{"name":"collections/c/engines/e/sessions/` + itoa(n) + `"}}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()

		// The first session is the one the tenant has forgotten.
		if strings.Contains(body, "sessions/1") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Session with name \"projects/282342753066/locations/global/collections/default_collection/engines/e/sessions/1\" does not exist.","status":"NOT_FOUND"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]}}}`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	c := sessionTestClient(t, srv, rec, nil)
	// Prime the cache with the session the tenant will reject.
	c.enterpriseSession = "collections/c/engines/e/sessions/1"
	creates = 1

	if err := c.generateViaDiscoveryDirectStream("hello", nil, "", ConversationInfo{}, "gemini-4-hydrogen", nil, func(string) error { return nil }); err != nil {
		t.Fatalf("a stale session must not fail the request: %v", err)
	}

	if len(bodies) != 2 {
		t.Fatalf("expected the rejected request plus one retry, got %d", len(bodies))
	}
	if !strings.Contains(bodies[0], "sessions/1") {
		t.Errorf("first attempt should carry the cached session: %s", truncateBody(bodies[0]))
	}
	if strings.Contains(bodies[1], `"session"`) {
		t.Errorf("the retry must go out without a session: %s", truncateBody(bodies[1]))
	}
	if !strings.Contains(strings.Join(rec.logs, "\n"), "no longer knows session") {
		t.Errorf("the log must say the session was dropped: %v", rec.logs)
	}

	// The dead id must be forgotten, so the next turn starts from a fresh session.
	if got := c.enterpriseSessionName(); strings.Contains(got, "sessions/1") {
		t.Errorf("stale session is still cached: %q", got)
	}
}

// A 404 that is not about the session (wrong endpoint, bad configId) still fails.
func TestNonSession404StillFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			_, _ = w.Write([]byte(`{"createSessionResponse":{"session":{"name":"collections/c/engines/e/sessions/9"}}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found."}}`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	c := sessionTestClient(t, srv, rec, nil)

	err := c.generateViaDiscoveryDirectStream("hello", nil, "", ConversationInfo{}, "gemini-4-hydrogen", nil, func(string) error { return nil })
	if err == nil {
		t.Fatal("a 404 unrelated to the session must surface as an error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestSessionNotFound(t *testing.T) {
	cases := map[string]bool{
		`{"error":{"code":404,"message":"Session with name \"projects/1/locations/global/collections/c/engines/e/sessions/5\" does not exist.","status":"NOT_FOUND"}}`: true,
		`{"error":{"code":404,"message":"Session not found","status":"NOT_FOUND"}}`:                                                                                    true,
		`{"error":{"code":404,"message":"Requested entity was not found."}}`:                                                                                           false,
		`{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"session\""}}`:                                                                   false,
	}
	for body, want := range cases {
		if got := sessionNotFound([]byte(body)); got != want {
			t.Errorf("sessionNotFound(%.60s…) = %v, want %v", body, got, want)
		}
	}
}

func truncateBody(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// Discovery Engine answers a session it can no longer continue with an in-band
// FAILED_PRECONDITION ("Precondition check failed.") inside an HTTP 200 stream.
// Keeping that session makes every later turn fail with the same error, so the
// client must drop it and retry once in a fresh session.
func TestInStreamPreconditionDropsSessionAndRetries(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	creates := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			mu.Lock()
			creates++
			n := creates
			mu.Unlock()
			_, _ = w.Write([]byte(`{"createSessionResponse":{"session":{"name":"collections/c/engines/e/sessions/` + itoa(n) + `"}}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body, "sessions/1") {
			_, _ = w.Write([]byte(`[{"error":{"code":400,"message":"Precondition check failed.","status":"FAILED_PRECONDITION"}}]`))
			return
		}
		_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]}}}`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	c := sessionTestClient(t, srv, rec, nil)
	c.enterpriseSession = "collections/c/engines/e/sessions/1"
	creates = 1

	var got strings.Builder
	err := c.generateViaDiscoveryDirectStream("hello", nil, "", ConversationInfo{}, "gemini-4-neon", nil, func(delta string) error {
		got.WriteString(delta)
		return nil
	})
	if err != nil {
		t.Fatalf("in-stream FAILED_PRECONDITION on a session must not fail the turn: %v", err)
	}
	if got.String() != "ok" {
		t.Errorf("answer = %q, want ok from the fresh-session retry", got.String())
	}
	if len(bodies) != 2 {
		t.Fatalf("expected the rejected request plus one retry, got %d", len(bodies))
	}
	if !strings.Contains(bodies[0], "sessions/1") {
		t.Errorf("first attempt should carry the cached session: %s", truncateBody(bodies[0]))
	}
	if strings.Contains(bodies[1], `"session"`) {
		t.Errorf("the retry must go out without the poisoned session: %s", truncateBody(bodies[1]))
	}
	if !strings.Contains(rec.logText(), "FAILED_PRECONDITION") {
		t.Errorf("the log must mention the precondition drop: %v", rec.logText())
	}
	if got := c.enterpriseSessionName(); strings.Contains(got, "sessions/1") {
		t.Errorf("poisoned session is still cached: %q", got)
	}
}

// Same refusal delivered as an HTTP error body (not a 200 stream) must also
// drop the session and retry once.
func TestHTTPPreconditionDropsSessionAndRetries(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	creates := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			mu.Lock()
			creates++
			n := creates
			mu.Unlock()
			_, _ = w.Write([]byte(`{"createSessionResponse":{"session":{"name":"collections/c/engines/e/sessions/` + itoa(n) + `"}}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()

		if strings.Contains(body, "sessions/1") {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":409,"message":"Precondition check failed.","status":"FAILED_PRECONDITION"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]}}}`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	c := sessionTestClient(t, srv, rec, nil)
	c.enterpriseSession = "collections/c/engines/e/sessions/1"
	creates = 1

	if err := c.generateViaDiscoveryDirectStream("hello", nil, "", ConversationInfo{}, "gemini-4-neon", nil, func(string) error { return nil }); err != nil {
		t.Fatalf("HTTP FAILED_PRECONDITION on a session must not fail the turn: %v", err)
	}
	if len(bodies) != 2 {
		t.Fatalf("expected the rejected request plus one retry, got %d", len(bodies))
	}
	if strings.Contains(bodies[1], `"session"`) {
		t.Errorf("the retry must go out without the poisoned session: %s", truncateBody(bodies[1]))
	}
	if got := c.enterpriseSessionName(); strings.Contains(got, "sessions/1") {
		t.Errorf("poisoned session is still cached: %q", got)
	}
}

// With no session attached there is nothing to drop: the refusal must surface
// as an error instead of looping.
func TestPreconditionWithoutSessionSurfacesError(t *testing.T) {
	var mu sync.Mutex
	bodies := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		bodies++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"error":{"code":400,"message":"Precondition check failed.","status":"FAILED_PRECONDITION"}}]`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	rec.createErr = http.StatusUnauthorized
	c := sessionTestClient(t, srv, rec, nil)

	err := c.generateViaDiscoveryDirectStream("hello", nil, "", ConversationInfo{}, "gemini-4-neon", nil, func(string) error { return nil })
	if err == nil {
		t.Fatal("a precondition failure without a session must surface as an error")
	}
	if !strings.Contains(err.Error(), "Precondition check failed.") {
		t.Errorf("unexpected error: %v", err)
	}
	if bodies != 1 {
		t.Errorf("expected exactly 1 upstream call without a session, got %d", bodies)
	}
}

// A fresh (session-less) request that is still refused with FAILED_PRECONDITION
// means the inline transcript itself is over the tenant's budget: shrink it by
// dropping the oldest turns, remember the ceiling, and retry.
func TestInStreamPreconditionWithoutSessionShrinksPrompt(t *testing.T) {
	var mu sync.Mutex
	var queries []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "widgetCreateSession") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		query := ""
		if sReq, ok := payload["streamAssistRequest"].(map[string]any); ok {
			if q, ok := sReq["query"].(map[string]any); ok {
				if parts, ok := q["parts"].([]any); ok && len(parts) > 0 {
					if p0, ok := parts[0].(map[string]any); ok {
						query, _ = p0["text"].(string)
					}
				}
			}
		}
		mu.Lock()
		queries = append(queries, query)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if len(query) > 9000 {
			_, _ = w.Write([]byte(`[{"error":{"code":400,"message":"Precondition check failed.","status":"FAILED_PRECONDITION"}}]`))
			return
		}
		_, _ = w.Write([]byte(`{"streamAssistResponse":{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"ok"}}}]}}}`))
	}))
	defer srv.Close()

	rec := &sessionRecorder{}
	rec.createErr = http.StatusUnauthorized
	c := sessionTestClient(t, srv, rec, nil)

	prompt := strings.Repeat("LINE_OF_OLD_TRANSCRIPT_0123456789\n", 600) // ~20 KB
	if err := c.generateViaDiscoveryDirectStream(prompt, nil, "", ConversationInfo{}, "gemini-4-neon", nil, func(string) error { return nil }); err != nil {
		t.Fatalf("precondition on an oversized fresh-session prompt must shrink and succeed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 4 {
		t.Fatalf("expected 4 attempts (3 shrinks then success), got %d", len(queries))
	}
	if len(queries[0]) < 19000 {
		t.Errorf("first attempt should carry the full ~20k prompt, got %d chars", len(queries[0]))
	}
	if last := len(queries[len(queries)-1]); last > 9000 {
		t.Errorf("last attempt = %d chars, want the prompt shrunk under 9000", last)
	}
	if got := c.promptCeiling(); got <= 0 || got >= len(prompt) {
		t.Errorf("learned prompt ceiling = %d, want a limit below %d", got, len(prompt))
	}
}

func TestPreconditionFailed(t *testing.T) {
	cases := map[string]bool{
		`{"error":{"code":400,"message":"Precondition check failed.","status":"FAILED_PRECONDITION"}}`: true,
		`[{"error":{"code":400,"message":"Precondition check failed."}}]`:                              true,
		`{"error":{"code":400,"status":"FAILED_PRECONDITION"}}`:                                        true,
		`{"error":{"code":404,"message":"Session does not exist.","status":"NOT_FOUND"}}`:              false,
		`{"error":{"code":400,"message":"Invalid argument","status":"INVALID_ARGUMENT"}}`:              false,
		`{"error":{"code":500,"message":"Internal error"}}`:                                            false,
	}
	for body, want := range cases {
		if got := preconditionFailed([]byte(body)); got != want {
			t.Errorf("preconditionFailed(%.70s…) = %v, want %v", body, got, want)
		}
	}
}
