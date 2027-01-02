package format

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ikhsan3adi/gemini-web2api/internal/models"
)

// agentTranscript builds a long agent-style chat: system, first task, then
// `steps` rounds of assistant tool_call -> tool result, then a final user turn.
func agentTranscript(steps int, resultSize int) []models.OpenAIMessage {
	msgs := []models.OpenAIMessage{
		{Role: "system", Content: "You are WorkBuddy."},
		{Role: "user", Content: "ORIGINAL TASK: refactor the subpost pages."},
	}
	for i := 0; i < steps; i++ {
		id := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			models.OpenAIMessage{Role: "assistant", ToolCalls: []models.OpenAIToolCall{{
				ID: id, Type: "function",
				Function: models.OpenAIToolCallFunction{Name: "Edit", Arguments: fmt.Sprintf(`{"file_path":"public/js/file%d.js","old_string":"a","new_string":"b"}`, i)},
			}}},
			models.OpenAIMessage{Role: "tool", ToolCallID: id, Content: fmt.Sprintf("edited file%d ", i) + strings.Repeat("x", resultSize)},
		)
	}
	msgs = append(msgs, models.OpenAIMessage{Role: "user", Content: "LATEST QUESTION: run the tests now."})
	return msgs
}

func TestMessagesToBoundedPromptKeepsFullTranscriptWhenSmall(t *testing.T) {
	req := models.OpenAIChatRequest{Messages: agentTranscript(3, 100)}
	full, _, _ := MessagesToPrompt(req)
	got := MessagesToBoundedPrompt(req, len(full)+10)
	if got.Prompt != full || got.Omitted != 0 {
		t.Fatalf("small transcript must be returned unchanged (omitted=%d)", got.Omitted)
	}
	if len(got.Kept) != len(req.Messages) {
		t.Fatalf("Kept = %d messages, want all %d", len(got.Kept), len(req.Messages))
	}
}

func TestMessagesToBoundedPromptKeepsHeadDigestAndRecentTail(t *testing.T) {
	req := models.OpenAIChatRequest{
		Messages: agentTranscript(200, 2000),
		Tools: []models.OpenAITool{{Type: "function", Function: models.OpenAIFunction{
			Name: "Edit", Description: "edit a file", Parameters: map[string]any{"type": "object"},
		}}},
	}
	full, _, _ := MessagesToPrompt(req)
	const limit = 60000
	if len(full) <= limit {
		t.Fatalf("test transcript too small: %d", len(full))
	}
	got := MessagesToBoundedPrompt(req, limit)
	if got.Omitted == 0 {
		t.Fatal("expected older messages to be omitted")
	}
	if len(got.Prompt) > limit {
		t.Errorf("bounded prompt = %d chars, want <= %d", len(got.Prompt), limit)
	}
	for _, want := range []string{"# Tool Use", "You are WorkBuddy.", "ORIGINAL TASK", "LATEST QUESTION", "Gateway note", "Do not redo these steps", "- Edit file_path=public/js/file0.js"} {
		if !strings.Contains(got.Prompt, want) {
			t.Errorf("bounded prompt is missing %q", want)
		}
	}
	// The newest step must be present verbatim, the oldest tool result must not.
	if !strings.Contains(got.Prompt, "edited file199 ") {
		t.Error("most recent tool result missing")
	}
	if strings.Contains(got.Prompt, "edited file0 ") {
		t.Error("oldest tool result should have been omitted (only its digest line kept)")
	}
	// Order: head, note, tail.
	iTask := strings.Index(got.Prompt, "ORIGINAL TASK")
	iNote := strings.Index(got.Prompt, "Gateway note")
	iLast := strings.Index(got.Prompt, "LATEST QUESTION")
	if !(iTask < iNote && iNote < iLast) {
		t.Errorf("wrong order: task=%d note=%d latest=%d", iTask, iNote, iLast)
	}
	// Kept must start with system + first user and never open the tail with an orphan tool result.
	if len(got.Kept) < 3 || got.Kept[0].Role != "system" || got.Kept[1].Role != "user" || got.Kept[2].Role == "tool" {
		t.Errorf("unexpected kept head/tail boundary: %v %v %v", got.Kept[0].Role, got.Kept[1].Role, got.Kept[2].Role)
	}
	if got.Omitted+len(got.Kept) != len(req.Messages) {
		t.Errorf("omitted %d + kept %d != %d", got.Omitted, len(got.Kept), len(req.Messages))
	}
}

func TestMessagesToBoundedPromptFallsBackWhenHeadTooLarge(t *testing.T) {
	msgs := agentTranscript(20, 100)
	msgs[1].Content = strings.Repeat("HUGE TASK ", 20000) // ~200 KB first message
	req := models.OpenAIChatRequest{Messages: msgs}
	full, _, _ := MessagesToPrompt(req)
	got := MessagesToBoundedPrompt(req, 50000)
	if got.Omitted != 0 || got.Prompt != full {
		t.Fatal("when the head alone exceeds the budget the full transcript must be returned for the normal budget logic")
	}
}

func TestOmittedStepsDigestSummarisesAndCaps(t *testing.T) {
	msgs := []models.OpenAIMessage{
		{Role: "user", Content: "please also   update\nthe docs"},
		{Role: "assistant", ToolCalls: []models.OpenAIToolCall{{ID: "a", Function: models.OpenAIToolCallFunction{
			Name: "DeferExecuteTool", Arguments: `{"tool_name":"mcp__github__create_pull_request","params":{"owner":"Hau04","repo":"x","title":"Fix"}}`,
		}}}},
		{Role: "tool", ToolCallID: "a", Content: "Error: 403 forbidden"},
		{Role: "assistant", ToolCalls: []models.OpenAIToolCall{{ID: "b", Function: models.OpenAIToolCallFunction{Name: "Bash", Arguments: `{"command":"go test ./..."}`}}}},
		{Role: "tool", ToolCallID: "b", Content: "ok all passed"},
	}
	d := OmittedStepsDigest(msgs, BuildToolCallNameMap(msgs), 4000)
	for _, want := range []string{
		"- user: please also update the docs",
		"- DeferExecuteTool tool_name=mcp__github__create_pull_request owner=Hau04 repo=x",
		"(DeferExecuteTool result: Error: 403 forbidden)",
		"- Bash command=go test ./...",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("digest missing %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "ok all passed") {
		t.Error("successful tool results should not be listed")
	}

	var many []models.OpenAIMessage
	for i := 0; i < 500; i++ {
		many = append(many, models.OpenAIMessage{Role: "assistant", ToolCalls: []models.OpenAIToolCall{{ID: fmt.Sprint(i), Function: models.OpenAIToolCallFunction{Name: "Read", Arguments: fmt.Sprintf(`{"file_path":"f%d.go"}`, i)}}}})
	}
	capped := OmittedStepsDigest(many, nil, 2000)
	if len(capped) > 2100 {
		t.Errorf("digest = %d chars, want about <= 2000", len(capped))
	}
	if !strings.Contains(capped, "earlier steps not listed") || !strings.Contains(capped, "f499.go") {
		t.Errorf("capped digest must keep the newest steps and say how many were dropped:\n%s", capped[:200])
	}
}
