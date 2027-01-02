package format

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ikhsan3adi/gemini-web2api/internal/models"
)

// omittedDigestMaxChars caps the "steps already completed" digest that replaces
// the omitted middle of a bounded prompt.
const omittedDigestMaxChars = 12000

// BoundedPrompt is the result of MessagesToBoundedPrompt.
type BoundedPrompt struct {
	Prompt string
	Images []Image
	// Omitted is the number of messages left out of the middle (0 = the full
	// transcript fit and Prompt equals MessagesToPrompt's output).
	Omitted int
	// OmittedChars is the formatted size of the omitted messages.
	OmittedChars int
	// Kept lists the messages that are rendered in Prompt (all of them when
	// nothing was omitted).
	Kept []models.OpenAIMessage
}

// MessagesToBoundedPrompt renders req like MessagesToPrompt, but when the full
// transcript would exceed maxChars it keeps, in order:
//
//   - the "# Tool Use" preamble,
//   - the leading system/developer messages and the first user message (the
//     original task and the client's injected context),
//   - a gateway note with a one-line-per-step digest of the omitted middle,
//     so the model knows what was already done and does not redo it,
//   - the most recent whole messages that fit.
//
// Messages are never cut in half. When nothing can be omitted usefully (the
// head alone is too large, or only one message would be dropped) the full
// transcript is returned and the caller's normal prompt budget applies.
func MessagesToBoundedPrompt(req models.OpenAIChatRequest, maxChars int) BoundedPrompt {
	msgs := req.Messages
	full, fullImages, _ := MessagesToPrompt(req)
	if maxChars <= 0 || len(full) <= maxChars {
		return BoundedPrompt{Prompt: full, Images: fullImages, Kept: msgs}
	}

	names := BuildToolCallNameMap(msgs)
	formatted := make([]string, len(msgs))
	atts := make([][]Image, len(msgs))
	for i, msg := range msgs {
		text, a := ExtractMessageContent(msg)
		formatted[i] = formatMessagePartWithNames(msg, text, names)
		atts[i] = a
	}

	head := 0
	for head < len(msgs) && isSystemLikeRole(msgs[head].Role) {
		head++
	}
	if head < len(msgs) && isUserLikeRole(msgs[head].Role) {
		head++
	}
	if head >= len(msgs)-1 {
		return BoundedPrompt{Prompt: full, Images: fullImages, Kept: msgs}
	}

	preamble := toolUsePreamble(req)
	headLen := len(preamble)
	for i := 0; i < head; i++ {
		if formatted[i] != "" {
			headLen += len(formatted[i]) + 2
		}
	}
	// Reserve room for the gateway note (fixed text + digest).
	budget := maxChars - headLen - omittedDigestMaxChars - 1024
	if budget <= 0 {
		return BoundedPrompt{Prompt: full, Images: fullImages, Kept: msgs}
	}

	start := len(msgs)
	used := 0
	for i := len(msgs) - 1; i >= head; i-- {
		size := 0
		if formatted[i] != "" {
			size = len(formatted[i]) + 2
		}
		if used+size > budget {
			break
		}
		used += size
		start = i
	}
	if start == len(msgs) {
		// Even the newest message alone does not fit: nothing sensible to drop.
		return BoundedPrompt{Prompt: full, Images: fullImages, Kept: msgs}
	}
	// Do not open the recent window with tool results whose call was omitted.
	for start < len(msgs)-1 && strings.EqualFold(strings.TrimSpace(msgs[start].Role), "tool") {
		start++
	}
	if start-head < 2 {
		return BoundedPrompt{Prompt: full, Images: fullImages, Kept: msgs}
	}

	omittedChars := 0
	for i := head; i < start; i++ {
		omittedChars += len(formatted[i])
	}

	var parts []string
	var images []Image
	if preamble != "" {
		parts = append(parts, preamble)
	}
	for i := 0; i < head; i++ {
		images = append(images, atts[i]...)
		if formatted[i] != "" {
			parts = append(parts, formatted[i])
		}
	}
	parts = append(parts, omittedHistoryNote(msgs[head:start], names, omittedChars))
	for i := start; i < len(msgs); i++ {
		images = append(images, atts[i]...)
		if formatted[i] != "" {
			parts = append(parts, formatted[i])
		}
	}
	kept := make([]models.OpenAIMessage, 0, head+len(msgs)-start)
	kept = append(kept, msgs[:head]...)
	kept = append(kept, msgs[start:]...)
	return BoundedPrompt{
		Kept:         kept,
		Prompt:       strings.Join(parts, "\n\n"),
		Images:       images,
		Omitted:      start - head,
		OmittedChars: omittedChars,
	}
}

func isSystemLikeRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	return r == "system" || r == "developer"
}

func isUserLikeRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	return r == "user" || r == ""
}

// omittedHistoryNote tells the model that the middle of the conversation was
// left out and lists what was already done there.
func omittedHistoryNote(omitted []models.OpenAIMessage, names map[string]string, omittedChars int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Gateway note: this conversation continues in a new Gemini session. To keep the prompt small, %d earlier messages (%d chars) were left out between the first request above and the recent messages below.", len(omitted), omittedChars)
	if digest := OmittedStepsDigest(omitted, names, omittedDigestMaxChars); digest != "" {
		b.WriteString(" Steps already completed in the omitted part, oldest first:\n")
		b.WriteString(digest)
		b.WriteString("\n")
	} else {
		b.WriteString("\n")
	}
	b.WriteString("Do not redo these steps. If you need details from the omitted part, re-read the relevant files or the project notes instead of repeating the work.]")
	return b.String()
}

// OmittedStepsDigest summarises messages as one short line each: user
// instructions, assistant tool calls (name + key arguments) and short
// assistant replies. Tool results are skipped except for errors. When the
// digest would exceed maxChars the oldest lines are dropped first.
func OmittedStepsDigest(msgs []models.OpenAIMessage, names map[string]string, maxChars int) string {
	var lines []string
	add := func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		if n := len(lines); n > 0 && lines[n-1] == line {
			return
		}
		lines = append(lines, line)
	}
	for _, msg := range msgs {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		text, _ := ExtractMessageContent(msg)
		switch role {
		case "system", "developer":
			continue
		case "user", "":
			if t := oneLine(text, 200); t != "" {
				add("- user: " + t)
			}
		case "assistant":
			if len(msg.ToolCalls) == 0 {
				if t := oneLine(text, 120); t != "" {
					add("- assistant: " + t)
				}
				continue
			}
			for _, tc := range msg.ToolCalls {
				name := strings.TrimSpace(tc.Function.Name)
				if name == "" {
					name = "tool"
				}
				if args := summarizeToolArgs(tc.Function.Arguments); args != "" {
					add(fmt.Sprintf("- %s %s", name, args))
				} else {
					add("- " + name)
				}
			}
		case "tool":
			head := strings.ToLower(oneLine(text, 160))
			if strings.HasPrefix(head, "error") || strings.Contains(head, "exit code 1") || strings.Contains(head, "failed") {
				name := strings.TrimSpace(msg.Name)
				if name == "" {
					name = names[msg.ToolCallID]
				}
				if name == "" {
					name = "tool"
				}
				add(fmt.Sprintf("  (%s result: %s)", name, oneLine(text, 120)))
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	total := 0
	keepFrom := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if total+len(lines[i])+1 > maxChars {
			break
		}
		total += len(lines[i]) + 1
		keepFrom = i
	}
	out := lines[keepFrom:]
	if keepFrom > 0 {
		out = append([]string{fmt.Sprintf("- ... (%d earlier steps not listed)", keepFrom)}, out...)
	}
	return strings.Join(out, "\n")
}

// summarizeToolArgs picks the arguments that identify what a call did (paths,
// commands, queries) and renders them as short key=value pairs.
func summarizeToolArgs(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return oneLine(raw, 100)
	}
	// Deferred tool wrappers ({"tool_name": x, "params": {...}}) carry the real
	// arguments one level down.
	for _, k := range []string{"params", "parameters", "arguments", "args", "input"} {
		if inner, ok := obj[k].(map[string]any); ok {
			for ik, iv := range inner {
				if _, exists := obj[ik]; !exists {
					obj[ik] = iv
				}
			}
			delete(obj, k)
		}
	}
	priority := []string{"tool_name", "file_path", "filePath", "path", "notebook_path", "command", "cmd", "pattern", "query", "url", "owner", "repo", "title", "description", "name"}
	var parts []string
	used := map[string]bool{}
	for _, k := range priority {
		v, ok := obj[k]
		if !ok {
			continue
		}
		if s := argValue(v); s != "" {
			parts = append(parts, fmt.Sprintf("%s=%s", k, oneLine(s, 100)))
			used[k] = true
		}
		if len(parts) >= 3 {
			break
		}
	}
	if len(parts) == 0 {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s := argValue(obj[k]); s != "" {
				parts = append(parts, fmt.Sprintf("%s=%s", k, oneLine(s, 60)))
			}
			if len(parts) >= 2 {
				break
			}
		}
	}
	return strings.Join(parts, " ")
}

func argValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64, bool, int:
		return fmt.Sprint(t)
	default:
		return ""
	}
}

// oneLine collapses whitespace and truncates to maxRunes runes.
func oneLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return s
}
