package agentcore

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/tools"
)

// show_ui by reference (ADR-0086, docs/GENERATIVE-UI.md "A card a tool
// built"). The run gives show_ui two things through its context:
//
//   - the tool results the model can see: the replayed history the turn was
//     given (seed) plus this run's results recorded before the show_ui call
//     (the sink), newest first;
//   - a place to put the validated card it resolved, which the sink attaches
//     to that show_ui result's RunEntry and tool.result event as display data
//     only. The model is sent the same short UI_DISPLAYED acknowledgement as
//     for an inline card, never the spec.
//
// The seam only reads what this run already holds; it opens no scope, calls
// no tool and reads no other conversation.

// maxCapturedShowUISourceBytes bounds the pre-truncation governed tool output
// retained in memory for same-turn show_ui(from_result=...) resolution. It is
// large enough for a full 128 KiB card plus wrapper JSON (e.g. MCP card tools
// or run_python output) while keeping per-turn memory strictly capped.
const (
	maxCapturedShowUISourceBytes = 512 * 1024
	maxCapturedShowUISources     = 8
)

type fullToolOutput struct {
	callID    string
	truncated string
	governed  string
}

type governedToolOutputRecorderKey struct{}

type governedToolOutputRecorder func(callID, truncated, governed string)

func recordGovernedToolOutput(ctx context.Context, callID, truncated, governed string) {
	if ctx == nil || callID == "" || governed == "" || len(governed) > maxCapturedShowUISourceBytes {
		return
	}
	if rec, ok := ctx.Value(governedToolOutputRecorderKey{}).(governedToolOutputRecorder); ok && rec != nil {
		rec(callID, truncated, governed)
	}
}

// withShowUISeam installs the seam for this run on ctx.
func withShowUISeam(ctx context.Context, sink *streamSink, seed []fantasy.Message) context.Context {
	if sink == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, governedToolOutputRecorderKey{}, governedToolOutputRecorder(sink.noteFullToolOutput))
	seedResults := priorToolResultsFromMessages(seed)
	return tools.WithShowUISeam(ctx, tools.ShowUISeam{
		Results: func(callID string) []tools.PriorToolResult {
			run := sink.priorToolResults(callID)
			out := make([]tools.PriorToolResult, 0, len(run)+len(seedResults))
			for i := len(run) - 1; i >= 0; i-- {
				out = append(out, run[i])
			}
			for i := len(seedResults) - 1; i >= 0; i-- {
				out = append(out, seedResults[i])
			}
			return out
		},
		ShowCard: sink.noteShownCard,
	})
}

// bridgedToolName names a call by the tool it ran: a deferred tool reached
// through the tool_call bridge is recorded as "tool_call", with the real name
// in its input.
func bridgedToolName(name, input string) string {
	if name != toolNameToolCall {
		return name
	}
	var p struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(input), &p) == nil && strings.TrimSpace(p.Name) != "" {
		return strings.TrimSpace(p.Name)
	}
	return name
}

// BridgedToolName is bridgedToolName for other packages: the tool a call ran,
// reading the real name out of a tool_call bridge call's input.
func BridgedToolName(name, input string) string { return bridgedToolName(name, input) }

// callOrdered collects tool results in the order their CALLS were made, not
// the order they finished: two parallel calls to the same card tool finish in
// any order, and "newest" must mean the later call, the same way whether the
// results come from this run (completion order) or from replayed history
// (call order) (Codex P2 on #1819). A result whose call is not seen sorts at
// its own position.
type callOrdered struct {
	seq int
	// open holds, per call id, the calls with that id still waiting for a
	// result, oldest first. A provider may reuse an id across steps, so each
	// occurrence keeps its own position and name, and a result answers the
	// oldest open call with its id and its tool (the result's own tool name,
	// when it carries one), else the oldest open call with its id: the rule
	// the web applies when it binds results to calls (applyToolResult)
	// (Codex P2 on #1819).
	open map[string][]callOccurrence
	out  []orderedResult
}

type callOccurrence struct {
	pos  int
	raw  string // the tool name as called ("tool_call" for the bridge)
	name string // the tool it ran
}

type orderedResult struct {
	pos int
	r   tools.PriorToolResult
}

func newCallOrdered() *callOrdered {
	return &callOrdered{open: map[string][]callOccurrence{}}
}

func (c *callOrdered) call(id, name, input string) {
	c.seq++
	c.open[id] = append(c.open[id], callOccurrence{pos: c.seq, raw: name, name: bridgedToolName(name, input)})
}

// result records one result. r.Tool, when set, is the tool name the result
// was recorded under (the call's raw name), which picks among open calls
// sharing its id; it is replaced by the tool the matched call ran.
func (c *callOrdered) result(r tools.PriorToolResult) {
	c.seq++
	pos := c.seq
	if q := c.open[r.CallID]; len(q) > 0 {
		k := 0
		for i, o := range q {
			if r.Tool != "" && o.raw == r.Tool {
				k = i
				break
			}
		}
		pos = q[k].pos
		if q[k].name != "" {
			r.Tool = q[k].name
		}
		c.open[r.CallID] = slices.Delete(q, k, k+1)
	}
	c.out = append(c.out, orderedResult{pos: pos, r: r})
}

// oldestFirst returns the results in call order.
func (c *callOrdered) oldestFirst() []tools.PriorToolResult {
	sort.SliceStable(c.out, func(i, j int) bool { return c.out[i].pos < c.out[j].pos })
	out := make([]tools.PriorToolResult, len(c.out))
	for i, o := range c.out {
		out[i] = o.r
	}
	return out
}

// priorToolResultsFromMessages lists the tool results in the replayed
// history, oldest call first, each named by its call.
func priorToolResultsFromMessages(msgs []fantasy.Message) []tools.PriorToolResult {
	c := newCallOrdered()
	for _, m := range msgs {
		for _, part := range m.Content {
			if tc, ok := fantasy.AsMessagePart[fantasy.ToolCallPart](part); ok {
				c.call(tc.ToolCallID, tc.ToolName, tc.Input)
				continue
			}
			tr, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				continue
			}
			r := tools.PriorToolResult{CallID: tr.ToolCallID}
			if e, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](tr.Output); ok {
				r.IsErr = true
				if e.Error != nil {
					r.Text = e.Error.Error()
				}
			} else if txt, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](tr.Output); ok {
				r.Text = txt.Text
			} else {
				continue // media: never a card
			}
			c.result(r)
		}
	}
	return c.oldestFirst()
}

// priorToolResults lists this run's tool results the model had seen when it
// made the show_ui call `before`, oldest call first, each named by its call.
// Only entries recorded before that call (its latest occurrence) count: a
// sibling call made in the same step may already have finished when show_ui
// runs, but the model has not seen its result, so referencing it would
// depend on scheduling (Codex P2 on #1819). An unknown `before` (or "")
// lists every result.
func (s *streamSink) priorToolResults(before string) []tools.PriorToolResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := len(s.entries)
	for i := len(s.entries) - 1; before != "" && i >= 0; i-- {
		if e := s.entries[i]; e.Type == "tool_call" && e.ToolCallID == before {
			end = i
			break
		}
	}
	c := newCallOrdered()
	for _, e := range s.entries[:end] {
		switch e.Type {
		case "tool_call":
			c.call(e.ToolCallID, e.ToolName, e.ToolInput)
		case "tool_result":
			text := e.Text
			if !e.IsErr {
				if full, ok := s.lookupFullToolOutputLocked(e.ToolCallID, text); ok {
					text = full
				}
			}
			c.result(tools.PriorToolResult{CallID: e.ToolCallID, Tool: e.ToolName, Text: text, IsErr: e.IsErr})
		}
	}
	return c.oldestFirst()
}

// noteFullToolOutput remembers the pre-truncation governed text of a truncated
// tool result for same-turn show_ui(from_result=...) resolution, bounded in
// both per-entry byte size and total entry count.
func (s *streamSink) noteFullToolOutput(callID, truncated, governed string) {
	if callID == "" || governed == "" || len(governed) > maxCapturedShowUISourceBytes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.fullToolOutputs) >= maxCapturedShowUISources {
		s.fullToolOutputs = s.fullToolOutputs[1:]
	}
	s.fullToolOutputs = append(s.fullToolOutputs, fullToolOutput{
		callID:    callID,
		truncated: truncated,
		governed:  governed,
	})
}

// lookupFullToolOutputLocked returns the pre-truncation governed text matching
// (callID, displayedText), tolerating a post_tool_use hook fragment appended
// after the truncated envelope. Caller holds s.mu.
func (s *streamSink) lookupFullToolOutputLocked(callID, displayedText string) (string, bool) {
	for i := len(s.fullToolOutputs) - 1; i >= 0; i-- {
		entry := s.fullToolOutputs[i]
		if entry.callID != callID {
			continue
		}
		if displayedText == entry.truncated || strings.HasPrefix(displayedText, entry.truncated+"\n\n") {
			return entry.governed, true
		}
	}
	return "", false
}

// shownCard is one validated spec waiting for its show_ui result: the
// acknowledgement show_ui returned with it, and the spec.
type shownCard struct{ ack, spec string }

// noteShownCard holds the validated spec show_ui resolved for callID until
// that call's result is recorded (onToolResult). A provider may reuse a call
// id, even for parallel calls, so each occurrence is queued with the
// acknowledgement it returned rather than overwriting the last (Codex P2 on
// #1819).
func (s *streamSink) noteShownCard(callID, ack, spec string) {
	if callID == "" || spec == "" {
		return
	}
	s.mu.Lock()
	if s.shownCards == nil {
		s.shownCards = map[string][]shownCard{}
	}
	s.shownCards[callID] = append(s.shownCards[callID], shownCard{ack: ack, spec: spec})
	s.mu.Unlock()
}

// takeShownCard returns and forgets the card held for a show_ui result. It is
// attached only to the success it was resolved for: the held occurrence whose
// acknowledgement is this result's text, or opens it before a post_tool_use
// hook's fragment (the first, when occurrences of a reused id returned the
// same text). A show_ui result that is an error, or whose text no held
// acknowledgement matches (a governance rewrite, a contained panic), gets
// none, and still consumes its id's oldest held card: that card belonged to
// this failed call, and left queued it could be attached to a later reuse of
// the id with the same acknowledgement (Codex P2 on #1819). A spec the secret
// redaction would change is dropped rather than shown altered. Caller holds
// s.mu.
func (s *streamSink) takeShownCard(id, name, text string, isErr bool) string {
	held := s.shownCards[id]
	if len(held) == 0 || name != tools.ShowUIToolName {
		return ""
	}
	i := -1
	if !isErr && strings.HasPrefix(text, "UI_DISPLAYED") {
		i = heldFor(held, text)
	}
	take := i
	if take < 0 {
		take = 0
	}
	c := held[take]
	held = slices.Delete(held, take, take+1)
	if len(held) > 0 {
		s.shownCards[id] = held
	} else {
		delete(s.shownCards, id)
	}
	if i < 0 || toolRedactor().Redact(c.spec) != c.spec {
		return ""
	}
	return c.spec
}

// heldFor picks the held occurrence a show_ui result answers: one whose
// acknowledgement is the result's text, else one whose acknowledgement the
// text continues with a post_tool_use hook fragment (appendHookContext adds
// "\n\n<fragment>" after the tool's own text; Codex P2 on #1819). -1 when
// none matches.
func heldFor(held []shownCard, text string) int {
	for i, c := range held {
		if c.ack == text {
			return i
		}
	}
	for i, c := range held {
		if strings.HasPrefix(text, c.ack+"\n\n") {
			return i
		}
	}
	return -1
}
