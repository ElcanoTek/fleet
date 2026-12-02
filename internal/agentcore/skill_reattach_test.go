package agentcore

// Tests for keeping skill instructions through compaction (skill_reattach.go).
// The production case: a Choozle deal-quality-check turn read
// user-skills/deal-quality-check/SKILL.md, compacted twice after that read,
// and finished from a summary that only named the skill. These pin that a
// compaction carries the skill file's full text, that a second compaction
// carries it forward, that only whole-file reads are copied, and that the
// copy neither inflates the summarizer's input nor makes compaction thrash.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/fantasy"
)

const testSkillPath = "user-skills/deal-quality-check/SKILL.md"

// testSkillText stands in for a skill file: rules a summary would lose.
var testSkillText = "---\nname: deal-quality-check\ndescription: Check PMP deals\n---\n# Scoring\nVerdict labels: Good / Review / Block.\nScore = rated rows in category / rated rows.\n"

// skillExchange is one assistant call of tool with input and its text result.
func skillExchange(id, tool, input, result string) []fantasy.Message {
	return []fantasy.Message{
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: id, ToolName: tool, Input: input}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: id, Output: fantasy.ToolResultOutputContentText{Text: result}}}},
	}
}

// skillHistory joins messages into one preallocated history.
func skillHistory(parts ...[]fantasy.Message) []fantasy.Message {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]fantasy.Message, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func skillHead(text string) []fantasy.Message { return []fantasy.Message{fantasy.NewUserMessage(text)} }

func viewFileInput(path string) string {
	b, _ := json.Marshal(map[string]any{"path": path})
	return string(b)
}

func bashInput(cmd string) string {
	b, _ := json.Marshal(map[string]any{"command": cmd})
	return string(b)
}

func bashOutput(exit int, stdout string) string {
	b, _ := json.Marshal(map[string]any{"exit_code": exit, "stdout": stdout, "stderr": ""})
	return string(b)
}

// viewFileResult is view_file's real result shape: the content, then the
// sha256 trailer.
func viewFileResult(text string) string {
	return text + "\n\n(file metadata: sha256=abc123 size=99 bytes — pass sha256 as expected_hash to edit_file or write_file to guard against concurrent changes)"
}

func TestSkillFileReads(t *testing.T) {
	text := func(s string) fantasy.ToolResultOutputContent { return fantasy.ToolResultOutputContentText{Text: s} }
	call := func(tool, input string) fantasy.ToolCallPart {
		return fantasy.ToolCallPart{ToolCallID: "c", ToolName: tool, Input: input}
	}
	cases := []struct {
		name     string
		call     fantasy.ToolCallPart
		result   fantasy.ToolResultOutputContent
		wantPath []string
		wantText string
	}{
		{"view_file whole file, trailer stripped", call("view_file", viewFileInput(testSkillPath)), text(viewFileResult(testSkillText)), []string{testSkillPath}, testSkillText},
		{"view_file absolute path", call("view_file", viewFileInput("/workspace/skills/lens-classification/SKILL.md")), text("rules"), []string{"skills/lens-classification/SKILL.md"}, "rules"},
		{"view_file paged read keeps no text", call("view_file", `{"path":"`+testSkillPath+`","offset":100}`), text("tail of file"), []string{testSkillPath}, ""},
		{"view_file cut by the read limit keeps no text", call("view_file", viewFileInput(testSkillPath)), text("partial\n... (reading limit of 10 bytes reached. Total size: 99 bytes. Use offset=10 to read more)"), []string{testSkillPath}, ""},
		{"view_file elided keeps no text", call("view_file", viewFileInput(testSkillPath)), text("[tool output truncated]\ntool: view_file\n"), []string{testSkillPath}, ""},
		{"view_file error keeps no text", call("view_file", viewFileInput(testSkillPath)), fantasy.ToolResultOutputContentError{}, []string{testSkillPath}, ""},
		{"view_file of a non-skill file", call("view_file", viewFileInput("notes/SKILL.md.bak")), text("x"), nil, ""},
		{"view_file of a lookalike directory", call("view_file", viewFileInput("my-skills/x/SKILL.md")), text("x"), nil, ""},
		{"bash plain cat", call("bash", bashInput("cat "+testSkillPath)), text(bashOutput(0, testSkillText)), []string{testSkillPath}, testSkillText},
		{"bash plain cat, quoted absolute", call("bash", bashInput(`cat "/workspace/`+testSkillPath+`"`)), text(bashOutput(0, testSkillText)), []string{testSkillPath}, testSkillText},
		{"bash failed cat keeps no text", call("bash", bashInput("cat "+testSkillPath)), text(bashOutput(1, "")), []string{testSkillPath}, ""},
		{"bash compound command keeps no text", call("bash", bashInput("ls user-skills; wc -c "+testSkillPath+"; cat "+testSkillPath)), text(bashOutput(0, "listing\n"+testSkillText)), []string{testSkillPath}, ""},
		{"bash two skills", call("bash", bashInput("cat skills/a/SKILL.md skills/b/SKILL.md")), text(bashOutput(0, "both")), []string{"skills/a/SKILL.md", "skills/b/SKILL.md"}, ""},
		{"run_python read keeps no text", call("run_python", `{"code":"print(open('`+testSkillPath+`').read())"}`), text(`{"status":"success","output":"..."}`), []string{testSkillPath}, ""},
		{"other tools do not count", call("propose_skill", `{"path":"`+testSkillPath+`"}`), text("staged"), nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := skillFileReads(tc.call, tc.result)
			if len(got) != len(tc.wantPath) {
				t.Fatalf("reads = %+v, want paths %v", got, tc.wantPath)
			}
			for i, p := range tc.wantPath {
				if got[i].path != p {
					t.Errorf("path[%d] = %q, want %q", i, got[i].path, p)
				}
			}
			if len(got) > 0 && got[0].text != tc.wantText {
				t.Errorf("text = %q, want %q", got[0].text, tc.wantText)
			}
		})
	}
}

// skillTurn is the shape of the production turn: the user's request, a read of
// the skill, then enough work that the read falls in the compacted middle.
func skillTurn(work int) []fantasy.Message {
	return skillHistory(skillHead("/deal-quality-check FreeWheel deals"),
		skillExchange("read-1", "view_file", viewFileInput(testSkillPath), viewFileResult(testSkillText)),
		fillerMessages(work, 8))
}

func countSkillCopies(msgs []fantasy.Message) int {
	n := 0
	for _, m := range msgs {
		n += strings.Count(msgText(m), skillCopyBegin+testSkillPath)
	}
	return n
}

func TestForceCompact_KeepsSkillTextThroughTwoCompactions(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	out := e.forceCompactMessageHistory(context.Background(), skillTurn(30))

	summary := msgText(out[1])
	if !strings.Contains(summary, skillReattachMarker) || !strings.Contains(summary, "Score = rated rows in category / rated rows.") {
		t.Fatalf("summary must carry the skill's full text:\n%s", summary)
	}
	if strings.Contains(summary, "file metadata: sha256") {
		t.Fatalf("view_file's trailer must not be copied:\n%s", summary)
	}
	if got := e.compactions[0].Skills; len(got) != 1 || got[0] != testSkillPath {
		t.Fatalf("record.Skills = %v, want [%s]", got, testSkillPath)
	}
	if got := e.lastForcedCompaction.keptSkills; len(got) != 1 || got[0] != testSkillPath {
		t.Fatalf("forced stats keptSkills = %v", got)
	}

	// The second compaction drops the first summary, not the read: the copy
	// must come forward, once.
	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	out2 := e.forceCompactMessageHistory(context.Background(), grown)
	if got := countSkillCopies(out2); got != 1 {
		t.Fatalf("want exactly one copy of the skill after two compactions, got %d", got)
	}
	if !strings.Contains(msgText(out2[1]), "Verdict labels: Good / Review / Block.") {
		t.Fatalf("second summary lost the skill text:\n%s", msgText(out2[1]))
	}
}

func TestProactiveCompact_KeepsSkillTextAndReplaysIt(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	msgs := skillTurn(20)
	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if countSkillCopies(res.messages) != 1 {
		t.Fatalf("summary must carry the skill once:\n%s", msgText(res.messages[1]))
	}
	if len(res.keptSkills) != 1 || res.keptSkills[0] != testSkillPath {
		t.Fatalf("keptSkills = %v", res.keptSkills)
	}
	// A later turn (or a resumed one) rebuilds the history from the record:
	// the skill text is there exactly as the model saw it.
	replayed := ApplyCompactionRecords(msgs, e.compactionsSnapshot())
	if msgText(replayed[1]) != msgText(res.messages[1]) {
		t.Fatalf("replayed summary differs:\n%s\n---\n%s", msgText(replayed[1]), msgText(res.messages[1]))
	}
}

func TestProactiveCompact_SkillStillShownIsNotCopied(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	// The skill is read in the dropped half AND again in the kept half: the
	// kept read still shows it, so the summary adds no copy.
	msgs := skillTurn(10)
	msgs = append(msgs, skillExchange("read-2", "view_file", viewFileInput(testSkillPath), viewFileResult(testSkillText))...)
	msgs = append(msgs, fillerMessages(10, 8)...)
	res := e.proactiveCompact(context.Background(), msgs)
	if !res.compacted {
		t.Fatal("expected compaction")
	}
	if strings.Contains(msgText(res.messages[1]), skillReattachMarker) {
		t.Fatalf("a skill the kept half shows must not be copied:\n%s", msgText(res.messages[1]))
	}
}

func TestCompaction_SkillReadWithoutTextAsksForReread(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	msgs := skillHistory(skillHead("HEAD"),
		skillExchange("r", "bash", bashInput("ls user-skills && cat "+testSkillPath), bashOutput(0, "x\n"+testSkillText)),
		fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), msgs)
	summary := msgText(out[1])
	if !strings.Contains(summary, skillRereadPrefix+testSkillPath) {
		t.Fatalf("a read that cannot be copied must ask for a re-read:\n%s", summary)
	}
	if strings.Contains(summary, skillCopyBegin) {
		t.Fatalf("no partial copy may be kept:\n%s", summary)
	}
	if len(e.compactions[0].Skills) != 0 {
		t.Fatalf("record.Skills names only full copies, got %v", e.compactions[0].Skills)
	}
	// The re-read note itself carries forward.
	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	out2 := e.forceCompactMessageHistory(context.Background(), grown)
	if !strings.Contains(msgText(out2[1]), skillRereadPrefix+testSkillPath) {
		t.Fatalf("re-read note lost on the second compaction:\n%s", msgText(out2[1]))
	}
}

func TestCompaction_OversizedSkillAsksForReread(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	big := strings.Repeat("r", maxReattachedSkillBytes+1)
	msgs := skillHistory(skillHead("HEAD"), skillExchange("r", "view_file", viewFileInput(testSkillPath), big), fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), msgs)
	summary := msgText(out[1])
	if strings.Contains(summary, big) || !strings.Contains(summary, skillRereadPrefix+testSkillPath) {
		t.Fatalf("an oversized skill must be a re-read note, summary is %d bytes", len(summary))
	}
}

func TestCompactionSummarizeInput_StripsCarriedSkillText(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	var seen []fantasy.Message
	e.compactionSummarizer = func(_ context.Context, in CompactionSummarizeInput) fantasy.Message {
		seen = in.Droppable
		return fantasy.NewUserMessage(compactionSummaryPrefix + "] LLM summary")
	}
	out := e.forceCompactMessageHistory(context.Background(), skillTurn(30))
	if !strings.Contains(msgText(out[1]), "LLM summary") || countSkillCopies(out) != 1 {
		t.Fatalf("the model's summary must be followed by the skill copy:\n%s", msgText(out[1]))
	}

	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	e.forceCompactMessageHistory(context.Background(), grown)
	for _, m := range seen {
		text := msgText(m)
		if strings.Contains(text, "Score = rated rows") {
			t.Fatalf("summarizer input must not carry the skill text again:\n%s", text)
		}
		if strings.Contains(text, skillReattachMarker) && !strings.Contains(text, testSkillPath) {
			t.Fatalf("the stripped line must still name the skill file:\n%s", text)
		}
	}
	// The live history itself is untouched by the stripping.
	if countSkillCopies(grown) != 1 {
		t.Fatal("stripping for the summarizer must not change the history")
	}
}

func TestSkillFilesToReattach_NewestFirstCaps(t *testing.T) {
	dropped := make([]fantasy.Message, 0, 2*(maxReattachedSkills+2))
	for i := range maxReattachedSkills + 2 {
		path := "skills/s" + string(rune('a'+i)) + "/SKILL.md"
		dropped = append(dropped, skillExchange("c"+string(rune('a'+i)), "view_file", viewFileInput(path), "rules "+path)...)
	}
	got := skillFilesToReattach(dropped, nil)
	if len(got) != maxReattachedSkills {
		t.Fatalf("want %d skills, got %d", maxReattachedSkills, len(got))
	}
	// The newest are kept, oldest first.
	if got[len(got)-1].path != "skills/sj/SKILL.md" || got[0].path != "skills/sc/SKILL.md" {
		t.Fatalf("wrong selection: first %s last %s", got[0].path, got[len(got)-1].path)
	}

	// A later read without text keeps the earlier whole copy.
	mixed := append(skillExchange("a", "view_file", viewFileInput(testSkillPath), testSkillText),
		skillExchange("b", "run_python", `{"code":"open('`+testSkillPath+`')"}`, "ok")...)
	got = skillFilesToReattach(mixed, nil)
	if len(got) != 1 || got[0].text != testSkillText {
		t.Fatalf("a whole copy must survive a later partial read: %+v", got)
	}
}

func TestParseSkillReattachBlock_RoundTrip(t *testing.T) {
	tricky := "body with a line\n----- END SKILL FILE skills/other/SKILL.md -----\nthat closes another fence"
	copies := []skillFileCopy{
		{path: testSkillPath, text: testSkillText},
		{path: "skills/x/SKILL.md", text: tricky},
		{path: "skills/y/SKILL.md"},
	}
	block := renderSkillReattachBlock(copies)
	got := parseSkillReattachBlock("[context compaction] summary" + block)
	if len(got) != 3 {
		t.Fatalf("parsed %d copies, want 3: %+v", len(got), got)
	}
	if got[0].text != strings.TrimRight(testSkillText, "\n") || got[1].text != tricky || got[2].text != "" || got[2].path != "skills/y/SKILL.md" {
		t.Fatalf("round trip lost text: %+v", got)
	}
	if paths := keptSkillPaths(block); len(paths) != 2 {
		t.Fatalf("keptSkillPaths = %v", paths)
	}
}

func TestElision_KeepsSkillFileReads(t *testing.T) {
	skill := strings.Repeat("rule ", 2000)
	msgs := skillHistory(skillHead("HEAD"),
		skillExchange("skill", "view_file", viewFileInput(testSkillPath), skill),
		skillExchange("data", "fetch", `{"q":1}`, strings.Repeat("d", 10000)))
	for i := range elisionMinRecentExchanges + 1 {
		msgs = append(msgs, skillExchange("recent"+string(rune('a'+i)), "fetch", `{}`, "ok")...)
	}
	res := elideStaleToolResults(msgs, 0)
	if res.stubs != 1 {
		t.Fatalf("want only the data result stubbed, got %d stubs", res.stubs)
	}
	if text, _ := toolResultOutputText(res.messages[2].Content[0].(fantasy.ToolResultPart).Output); text != skill {
		t.Fatal("the skill read must stay whole")
	}
}

func TestWindowCompactionFutile_DiscountsCarriedSkillText(t *testing.T) {
	// A turn of few, large steps: the only droppable message is the summary,
	// and almost all of it is skill text a new summary would attach again.
	summary := fantasy.NewUserMessage(compactionSummaryPrefix + "] short" +
		renderSkillReattachBlock([]skillFileCopy{{path: testSkillPath, text: strings.Repeat("s", 40000)}}))
	msgs := skillHistory(skillHead("HEAD"), []fantasy.Message{summary}, skillExchange("big", "fetch", `{}`, strings.Repeat("d", 40000)))
	if !windowCompactionFutile(msgs) {
		t.Fatal("dropping a summary that is mostly carried skill text frees nothing: must be futile")
	}
}
