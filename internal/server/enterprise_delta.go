package server

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ikhsan3adi/gemini-web2api/internal/format"
	"github.com/ikhsan3adi/gemini-web2api/internal/models"
)

func shortEnterpriseSessionID(session string) string {
	s := strings.TrimSpace(session)
	if i := strings.LastIndex(s, "/"); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return s
}

// prepareDirectEnterpriseTurn prepares prompt + attachments for a direct-mode
// request. On consumer origins it is a pass-through. On Gemini Enterprise
// (Discovery Engine) origins, assistant sessions are stateful on Google's side:
// re-sending the entire 350 KB multi-turn transcript on every turn bloats the
// session quadratically until Discovery Engine rejects it with PROMPT_TOO_LARGE
// and forces slow models (e.g. gemini-4-neon) past the 300s timeout.
//
// When BridgeDeltaContext is enabled and convKey already owns a session whose
// committed message fingerprints match the leading prefix of req.Messages, only
// the newly appended turn(s) are sent, while fullFallback preserves a formatted
// transcript in case the session was forgotten or full and has to be evicted
// mid-turn.
//
// When the client rewrote or compacted earlier messages, the session is kept as
// long as the last message it holds is still in the transcript
// (EnterpriseReuseOnRewrite): only what follows that message is sent.
//
// Whenever a fresh session has to carry the transcript, the prompt is bounded by
// EnterpriseFreshSessionMaxChars (recent whole messages + a digest of the
// omitted middle) so opening it takes seconds, not minutes.
func (a *App) prepareDirectEnterpriseTurn(
	req models.OpenAIChatRequest,
	convKey string,
	rawPrompt string,
	rawImages []format.Image,
	mediaSuffix string,
) (prompt string, images []format.Image, fullFallback string, deltaBaseSession string, commit func(usedSession string)) {
	if a.Gem == nil || !a.Gem.UsesDiscoveryEngine() {
		return rawPrompt + mediaSuffix, rawImages, "", "", nil
	}

	fingerprints := ConversationFingerprints(req)
	currentToolNames := format.AllowedToolNames(req.Tools)
	commit = func(usedSession string) {
		if a.Cfg.BridgeDeltaContext && strings.TrimSpace(usedSession) != "" {
			a.Gem.RecordEnterpriseSessionDelta(usedSession, fingerprints, currentToolNames)
		}
	}

	if a.Cfg.BridgeDeltaContext && convKey != "" && len(req.Messages) > 1 {
		if owned := a.Gem.OwnedEnterpriseSession(convKey); owned != "" {
			matchedPrefix, addedToolNames := a.Gem.MatchEnterpriseSessionDelta(owned, fingerprints, currentToolNames)
			if matchedPrefix > 1 && matchedPrefix-1 < len(req.Messages) {
				matchedMsgs := matchedPrefix - 1
				if deltaPrompt, deltaAtts, ok := a.buildEnterpriseDelta(req, matchedMsgs, addedToolNames, mediaSuffix); ok {
					fallback := a.freshSessionFallback(req, rawPrompt, mediaSuffix)
					a.Logf("Enterprise delta context active for session %s: sending %d/%d new message(s) (%d chars vs %d full, +%d added tools)",
						shortEnterpriseSessionID(owned), len(req.Messages)-matchedMsgs, len(req.Messages), len(deltaPrompt), len(rawPrompt)+len(mediaSuffix), len(addedToolNames))
					return deltaPrompt, deltaAtts, fallback, owned, commit
				}
			}

			// The transcript no longer extends what the session holds: the
			// client compacted or rewrote earlier messages. If the last
			// message the session already holds is still present, keep the
			// session (it has the full history) and send only what follows.
			if a.Cfg.EnterpriseReuseOnRewrite {
				prevFps, prevTools := a.Gem.EnterpriseSessionFingerprints(owned)
				if anchor, ok := findRewriteAnchor(prevFps, fingerprints); ok {
					if added, toolsOK := additiveToolChange(prevFps, fingerprints, prevTools, currentToolNames); toolsOK {
						if deltaPrompt, deltaAtts, ok := a.buildEnterpriseDelta(req, anchor, added, mediaSuffix); ok {
							fallback := a.freshSessionFallback(req, rawPrompt, mediaSuffix)
							a.Logf("Enterprise: transcript for conversation %s was rewritten or compacted (first change at message %d) — reusing session %s and sending %d message(s) after the last one it holds (%d chars vs %d full)",
								convKey, firstFingerprintMismatch(prevFps, fingerprints), shortEnterpriseSessionID(owned), len(req.Messages)-anchor, len(deltaPrompt), len(rawPrompt)+len(mediaSuffix))
							return deltaPrompt, deltaAtts, fallback, owned, commit
						}
					}
				}
			}

			// Sending the whole transcript into the old session duplicates its
			// history and can push it over the tenant's budget, which Discovery
			// Engine answers with FAILED_PRECONDITION ("Precondition check
			// failed."). Start this conversation over in a fresh session: the
			// (bounded) transcript below carries what the model needs.
			a.Gem.DropEnterpriseSession(convKey)
			a.Logf("Enterprise: transcript for conversation %s no longer matches session %s (history compacted or rewritten) — starting a fresh session for this turn",
				convKey, shortEnterpriseSessionID(owned))
		}
	}

	fullPrompt, fullImages := a.boundedFreshSessionPrompt(req, rawPrompt, rawImages)
	fullPrompt += mediaSuffix
	return fullPrompt, fullImages, "", "", commit
}

// buildEnterpriseDelta formats req.Messages[matchedMsgs:] as a delta turn for a
// session that already holds the earlier messages.
func (a *App) buildEnterpriseDelta(req models.OpenAIChatRequest, matchedMsgs int, addedToolNames []string, mediaSuffix string) (string, []format.Image, bool) {
	if matchedMsgs <= 0 || matchedMsgs >= len(req.Messages) {
		return "", nil, false
	}
	priorToolNames := format.BuildToolCallNameMap(req.Messages[:matchedMsgs])
	deltaPrompt, deltaAtts := format.MessagesToDeltaPromptWithNames(req.Messages[matchedMsgs:], req.ToolChoice, priorToolNames)
	if strings.TrimSpace(deltaPrompt) == "" {
		return "", nil, false
	}
	if len(addedToolNames) > 0 {
		addedSet := make(map[string]bool, len(addedToolNames))
		for _, n := range addedToolNames {
			addedSet[n] = true
		}
		var addedDefs []models.OpenAITool
		for _, t := range req.Tools {
			n := strings.TrimSpace(t.Function.Name)
			if n == "" {
				n = strings.TrimSpace(t.Name)
			}
			if addedSet[n] {
				addedDefs = append(addedDefs, t)
			}
		}
		if compactAdded := format.CompactToolDefinitionsJSON(addedDefs); compactAdded != "" {
			deltaPrompt = fmt.Sprintf("[Newly added tools available in this session]:\n%s\n\n%s", compactAdded, deltaPrompt)
		}
	}

	lastMsg := req.Messages[len(req.Messages)-1]
	lastRole := lastMsg.Role
	if len(req.Tools) > 0 && (lastRole == "user" || lastRole == "") {
		if reminder := format.BuildDeltaToolReminder(req.Tools, req.ToolChoice); reminder != "" {
			deltaPrompt = deltaPrompt + "\n\n" + reminder
		}
	} else if len(req.Tools) > 0 && lastRole == "tool" {
		allToolNames := format.BuildToolCallNameMap(req.Messages)
		lastToolName := strings.TrimSpace(lastMsg.Name)
		if lastToolName == "" && lastMsg.ToolCallID != "" {
			lastToolName = allToolNames[lastMsg.ToolCallID]
		}
		if lastToolName == "ToolSearch" {
			if reminder := format.BuildToolSearchFollowUpReminder(req.Tools, req.ToolChoice); reminder != "" {
				deltaPrompt = deltaPrompt + "\n\n" + reminder
			}
		}
	}

	deltaPrompt, deltaAtts = a.attachEnterpriseContext(req.Messages[matchedMsgs:], deltaPrompt, deltaAtts)
	deltaPrompt += mediaSuffix
	return deltaPrompt, deltaAtts, true
}

// freshSessionFallback is the prompt a delta turn falls back to when its
// session is evicted mid-turn and a fresh session has to carry the transcript.
func (a *App) freshSessionFallback(req models.OpenAIChatRequest, rawPrompt, mediaSuffix string) string {
	limit := a.Cfg.EnterpriseFreshSessionMaxChars
	if limit <= 0 || len(rawPrompt) <= limit {
		return rawPrompt + mediaSuffix
	}
	bounded := format.MessagesToBoundedPrompt(req, limit)
	return bounded.Prompt + mediaSuffix
}

// boundedFreshSessionPrompt returns the prompt + attachments that open a fresh
// session for req, bounded by EnterpriseFreshSessionMaxChars.
func (a *App) boundedFreshSessionPrompt(req models.OpenAIChatRequest, rawPrompt string, rawImages []format.Image) (string, []format.Image) {
	limit := a.Cfg.EnterpriseFreshSessionMaxChars
	if limit <= 0 || len(rawPrompt) <= limit {
		return a.attachEnterpriseContext(req.Messages, rawPrompt, rawImages)
	}
	bounded := format.MessagesToBoundedPrompt(req, limit)
	if bounded.Omitted == 0 {
		return a.attachEnterpriseContext(req.Messages, rawPrompt, rawImages)
	}
	a.Logf("Enterprise: fresh-session prompt bounded to %d chars (was %d): kept %d message(s), left out %d older message(s) (%d chars) behind a digest of completed steps",
		len(bounded.Prompt), len(rawPrompt), len(bounded.Kept), bounded.Omitted, bounded.OmittedChars)
	return a.attachEnterpriseContext(bounded.Kept, bounded.Prompt, bounded.Images)
}

// rewriteAnchorMaxBack is how many of the session's most recent committed
// messages may themselves have been rewritten before reuse is abandoned.
const rewriteAnchorMaxBack = 6

// findRewriteAnchor locates, in the current fingerprints, the last message the
// session already holds after the client rewrote or compacted its transcript.
// Both slices start with the tool-definition digest; fps[i] is message i-1.
// It returns matchedMsgs such that req.Messages[matchedMsgs:] are the messages
// the session has not seen. The anchor must be confirmed by the message before
// it (so a repeated short message such as "continue" cannot anchor alone), and
// at least one new message must follow it.
func findRewriteAnchor(prev, cur []string) (matchedMsgs int, ok bool) {
	if len(prev) < 3 || len(cur) < 3 {
		return 0, false
	}
	lastIndex := make(map[string]int, len(cur))
	for i := 1; i < len(cur); i++ {
		lastIndex[cur[i]] = i
	}
	for back := 0; back < rewriteAnchorMaxBack; back++ {
		pi := len(prev) - 1 - back
		if pi < 2 {
			break
		}
		ci, found := lastIndex[prev[pi]]
		if !found || ci < 2 || cur[ci-1] != prev[pi-1] {
			continue
		}
		if ci >= len(cur)-1 {
			return 0, false
		}
		return ci, true
	}
	return 0, false
}

// additiveToolChange reports whether the tool set changed only by additions
// (or not at all) and returns the added names. A removed tool means the old
// session advertises tools the client no longer runs, so it must not be reused.
func additiveToolChange(prev, cur []string, prevTools, curTools map[string]bool) ([]string, bool) {
	if len(prev) > 0 && len(cur) > 0 && prev[0] == cur[0] {
		return nil, true
	}
	for name := range prevTools {
		if !curTools[name] {
			return nil, false
		}
	}
	var added []string
	for name := range curTools {
		if !prevTools[name] {
			added = append(added, name)
		}
	}
	sort.Strings(added)
	return added, true
}

// firstFingerprintMismatch returns the 0-based message index of the first
// message that differs between prev and cur (for logs).
func firstFingerprintMismatch(prev, cur []string) int {
	n := len(prev)
	if len(cur) < n {
		n = len(cur)
	}
	for i := 1; i < n; i++ {
		if prev[i] != cur[i] {
			return i - 1
		}
	}
	return n - 1
}
