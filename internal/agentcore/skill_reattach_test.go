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
	"strconv"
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
		{"view_file dot-relative path", call("view_file", viewFileInput("./skills/lens-classification/SKILL.md")), text("rules"), []string{"skills/lens-classification/SKILL.md"}, "rules"},
		{"view_file absolute path is not a workspace skill", call("view_file", viewFileInput("/opt/other/skills/x/SKILL.md")), text("rules"), nil, ""},
		{"view_file nested repo file is not a skill", call("view_file", viewFileInput("repo/skills/foo/SKILL.md")), text("other"), nil, ""},
		{"bash cat of a nested repo file is not a skill", call("bash", bashInput("cat repo/skills/foo/SKILL.md")), text(bashOutput(0, "other")), nil, ""},
		{"bash cat of a parent-dir file is not a skill", call("bash", bashInput("cat ../skills/foo/SKILL.md")), text(bashOutput(0, "other")), nil, ""},
		{"view_file paged read keeps no text", call("view_file", `{"path":"`+testSkillPath+`","offset":100}`), text("tail of file"), []string{testSkillPath}, ""},
		{"view_file cut by the read limit keeps no text", call("view_file", viewFileInput(testSkillPath)), text("partial\n... (reading limit of 10 bytes reached. Total size: 99 bytes. Use offset=10 to read more)"), []string{testSkillPath}, ""},
		{"view_file elided keeps no text", call("view_file", viewFileInput(testSkillPath)), text("[tool output truncated]\ntool: view_file\n"), []string{testSkillPath}, ""},
		{"view_file error keeps no text", call("view_file", viewFileInput(testSkillPath)), fantasy.ToolResultOutputContentError{}, []string{testSkillPath}, ""},
		{"view_file of a non-skill file", call("view_file", viewFileInput("notes/SKILL.md.bak")), text("x"), nil, ""},
		{"view_file of a lookalike directory", call("view_file", viewFileInput("my-skills/x/SKILL.md")), text("x"), nil, ""},
		{"bash plain cat", call("bash", bashInput("cat "+testSkillPath)), text(bashOutput(0, testSkillText)), []string{testSkillPath}, testSkillText},
		{"bash plain cat, quoted dot-relative", call("bash", bashInput(`cat "./`+testSkillPath+`"`)), text(bashOutput(0, testSkillText)), []string{testSkillPath}, testSkillText},
		{"bash failed cat keeps no text", call("bash", bashInput("cat "+testSkillPath)), text(bashOutput(1, "")), []string{testSkillPath}, ""},
		{"bash compound command keeps no text", call("bash", bashInput("ls user-skills; wc -c "+testSkillPath+"; cat "+testSkillPath)), text(bashOutput(0, "listing\n"+testSkillText)), []string{testSkillPath}, ""},
		{"bash two skills", call("bash", bashInput("cat skills/a/SKILL.md skills/b/SKILL.md")), text(bashOutput(0, "both")), []string{"skills/a/SKILL.md", "skills/b/SKILL.md"}, ""},
		{"run_python read keeps no text", call("run_python", `{"code":"print(open('`+testSkillPath+`').read())"}`), text(`{"status":"success","output":"..."}`), []string{testSkillPath}, ""},
		{"view_file of an unusually named bundle skill", call("view_file", viewFileInput("skills/_audit/SKILL.md")), text("rules"), []string{"skills/_audit/SKILL.md"}, "rules"},
		{"view_file of a skill named with a space", call("view_file", viewFileInput("skills/deal check/SKILL.md")), text("rules"), []string{"skills/deal check/SKILL.md"}, "rules"},
		{"view_file of a non-ASCII skill name", call("view_file", viewFileInput("skills/évaluation/SKILL.md")), text("rules"), []string{"skills/évaluation/SKILL.md"}, "rules"},
		{"bash plain cat of a quoted name with a space", call("bash", bashInput(`cat "skills/deal check/SKILL.md"`)), text(bashOutput(0, "rules")), []string{"skills/deal check/SKILL.md"}, "rules"},
		{"run_python of a quoted name with a space", call("run_python", `{"code":"open('skills/deal check/SKILL.md').read()"}`), text("ok"), []string{"skills/deal check/SKILL.md"}, ""},
		{"a parent directory is not a skill name", call("view_file", viewFileInput("skills/../SKILL.md")), text("x"), nil, ""},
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
		if strings.Contains(text, skillReattachMarker) {
			t.Fatalf("summarizer input must not carry the block:\n%s", text)
		}
		if strings.Contains(text, "(Skill files attached again") && !strings.Contains(text, testSkillPath) {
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
	got := skillFilesToReattach(dropped, nil, maxReattachedSkillsBytes)
	if len(got) != maxReattachedSkills+2 {
		t.Fatalf("every skill must be named, want %d, got %d", maxReattachedSkills+2, len(got))
	}
	// Oldest first; the newest maxReattachedSkills keep their text, the two
	// older ones are re-read notes.
	if got[0].path != "skills/sa/SKILL.md" || got[len(got)-1].path != "skills/sj/SKILL.md" {
		t.Fatalf("wrong order: first %s last %s", got[0].path, got[len(got)-1].path)
	}
	for i, c := range got {
		if wantText := i >= 2; (c.text != "") != wantText {
			t.Fatalf("skill %s: text kept = %v, want %v", c.path, c.text != "", wantText)
		}
	}
	block := renderSkillReattachBlock(got)
	for _, p := range []string{"skills/sa/SKILL.md", "skills/sb/SKILL.md"} {
		if !strings.Contains(block, skillRereadPrefix+p) {
			t.Fatalf("a skill past the cap must get a re-read line: %s", p)
		}
	}

	// A later read without text keeps the earlier whole copy.
	mixed := append(skillExchange("a", "view_file", viewFileInput(testSkillPath), testSkillText),
		skillExchange("b", "run_python", `{"code":"open('`+testSkillPath+`')"}`, "ok")...)
	got = skillFilesToReattach(mixed, nil, maxReattachedSkillsBytes)
	if len(got) != 1 || got[0].text != testSkillText {
		t.Fatalf("a whole copy must survive a later partial read: %+v", got)
	}

	// A line-range view_file read is a partial read: alone it retains only a
	// reread reference, and after a whole read it must not overwrite the full copy.
	lineRangeInput := `{"path":"` + testSkillPath + `","start_line":1,"end_line":2}`
	partialOnly := skillExchange("p1", "view_file", lineRangeInput, "L1: rule 1\nL2: rule 2\n... (showing lines 1-2 of 20. Use start_line=3 to read more)")
	got = skillFilesToReattach(partialOnly, nil, maxReattachedSkillsBytes)
	if len(got) != 1 || got[0].path != testSkillPath || got[0].text != "" {
		t.Fatalf("line-range skill read must retain reread reference only: %+v", got)
	}
	wholeThenLineRange := append(
		skillExchange("w1", "view_file", viewFileInput(testSkillPath), testSkillText),
		partialOnly...,
	)
	got = skillFilesToReattach(wholeThenLineRange, nil, maxReattachedSkillsBytes)
	if len(got) != 1 || got[0].text != testSkillText {
		t.Fatalf("whole skill copy must survive a later line-range read: %+v", got)
	}
}

func TestParseSkillReattachBlock_RoundTrip(t *testing.T) {
	// A skill may quote the block's own framing: the marker, its own END line,
	// a header and a trailer. None of it may end or hide a copy.
	tricky := "body\n" + skillReattachMarker + skillReattachIntro +
		"\n----- END SKILL FILE skills/x/SKILL.md -----\n" +
		skillCopyHeader("skills/z/SKILL.md", 3) + "\nabc\n" +
		skillRereadPrefix + "skills/q/SKILL.md\n" +
		skillTrailerOpen + "12" + skillTrailerTail + "\nlast line"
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
	if got[0].text != testSkillText || got[1].text != tricky || got[2].text != "" || got[2].path != "skills/y/SKILL.md" {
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
	if !windowCompactionFutile(msgs, maxReattachedSkillsBytes) {
		t.Fatal("dropping a summary that is mostly carried skill text frees nothing: must be futile")
	}
}

func TestCompaction_SkillQuotingTheFramingSurvivesTwoCompactions(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	tricky := testSkillText + "\nExample of what a kept block looks like:\n" + skillReattachMarker + skillReattachIntro +
		"----- END SKILL FILE " + testSkillPath + " -----\n" + skillTrailerOpen + "5" + skillTrailerTail + "\nFinal rule: always attach the CSV."
	msgs := skillHistory(skillHead("HEAD"),
		skillExchange("r", "view_file", viewFileInput(testSkillPath), viewFileResult(tricky)),
		fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), msgs)
	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	out2 := e.forceCompactMessageHistory(context.Background(), grown)
	got := parseSkillReattachBlock(msgText(out2[1]))
	if len(got) != 1 || got[0].path != testSkillPath || got[0].text != tricky {
		t.Fatalf("a skill quoting the framing must come through two compactions whole, got %+v", got)
	}
	if paths := e.compactions[1].Skills; len(paths) != 1 || paths[0] != testSkillPath {
		t.Fatalf("record.Skills = %v", paths)
	}
}

func TestParseSkillReattachBlock_IgnoresMalformedOrEchoedBlocks(t *testing.T) {
	block := renderSkillReattachBlock([]skillFileCopy{{path: testSkillPath, text: testSkillText}})
	// A summary that echoes the marker before the real block still parses the
	// real block.
	if got := parseSkillReattachBlock("summary " + skillReattachMarker + " echoed" + block); len(got) != 1 {
		t.Fatalf("echoed marker confused the parser: %+v", got)
	}
	// Text after the block (not ours) means there is no block at the end.
	if got := parseSkillReattachBlock("summary" + block + "\nmore text"); got != nil {
		t.Fatalf("a block not at the end must not parse: %+v", got)
	}
	// A wrong length is rejected rather than misread.
	bad := strings.Replace(block, skillTrailerOpen, skillTrailerOpen+"1", 1)
	if got := parseSkillReattachBlock("summary" + bad); got != nil {
		t.Fatalf("a wrong trailer length must not parse: %+v", got)
	}
}

func TestCompaction_RereadNotesKeepTheirPlaceAcrossCompactions(t *testing.T) {
	// Ten skills read in order: the two oldest become re-read notes. Repeated
	// compactions must keep eight full copies and the notes in read order,
	// not shrink the copies as notes drift to the newest position.
	e := newMockEngine(t, &mockModel{})
	parts := make([][]fantasy.Message, 0, maxReattachedSkills+4)
	parts = append(parts, skillHead("HEAD"))
	for i := range maxReattachedSkills + 2 {
		path := "skills/s" + string(rune('a'+i)) + "/SKILL.md"
		parts = append(parts, skillExchange("c"+string(rune('a'+i)), "view_file", viewFileInput(path), "rules "+path))
	}
	parts = append(parts, fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), skillHistory(parts...))
	for round := range 3 {
		got := parseSkillReattachBlock(msgText(out[1]))
		if len(got) != maxReattachedSkills+2 {
			t.Fatalf("round %d: want %d entries, got %d", round, maxReattachedSkills+2, len(got))
		}
		full := 0
		for i, c := range got {
			if want := "skills/s" + string(rune('a'+i)) + "/SKILL.md"; c.path != want {
				t.Fatalf("round %d: entry %d is %s, want %s (read order lost)", round, i, c.path, want)
			}
			if c.text != "" {
				full++
			}
		}
		if full != maxReattachedSkills {
			t.Fatalf("round %d: %d full copies, want %d", round, full, maxReattachedSkills)
		}
		grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
		out = e.forceCompactMessageHistory(context.Background(), grown)
	}
}

func TestWindowCompactionFutile_CountsCopiesTheKeptPartMakesRedundant(t *testing.T) {
	// The droppable summary carries a large copy, but the kept part shows a
	// newer full read of the same skill: the new summary will not carry the
	// copy, so dropping it is real gain.
	big := strings.Repeat("s", 40000)
	summary := fantasy.NewUserMessage(compactionSummaryPrefix + "] short" +
		renderSkillReattachBlock([]skillFileCopy{{path: testSkillPath, text: big}}))
	msgs := skillHistory(skillHead("HEAD"), []fantasy.Message{summary},
		skillExchange("re", "view_file", viewFileInput(testSkillPath), big))
	if windowCompactionFutile(msgs, maxReattachedSkillsBytes) {
		t.Fatal("a copy the kept part makes redundant is gain: must not be futile")
	}
}

func TestSkillReattachBudget_FollowsTheModelWindow(t *testing.T) {
	window := 65536
	small := skillReattachBudget(windowModel(window))
	if small >= maxReattachedSkillsBytes || small > int(float64(window)*skillReattachWindowShare)*skillReattachBytesPerToken {
		t.Fatalf("a 64K window must get a smaller budget, got %d", small)
	}
	if got := skillReattachBudget(windowModel(1_000_000)); got != maxReattachedSkillsBytes {
		t.Fatalf("a large window keeps the fixed cap, got %d", got)
	}
	// Over the budget, a skill is a re-read note, not a copy.
	text := strings.Repeat("r", small+1)
	got := skillFilesToReattach(skillExchange("a", "view_file", viewFileInput(testSkillPath), text), nil, small)
	if len(got) != 1 || got[0].text != "" {
		t.Fatalf("a skill over the window budget must be a re-read note: %+v", got)
	}
}

// windowModel is a model whose context window is declared as tokens.
func windowModel(tokens int) fantasy.LanguageModel {
	return &providerNamedModel{
		LanguageModel:       &mockModel{},
		providerName:        "local",
		providerType:        ProviderTypeAnthropic,
		contextWindowTokens: tokens,
	}
}

func TestCompaction_SpacedSkillNameSurvivesTwoCompactions(t *testing.T) {
	e := newMockEngine(t, &mockModel{})
	spaced := "skills/deal check/SKILL.md"
	msgs := skillHistory(skillHead("HEAD"),
		skillExchange("r", "view_file", viewFileInput(spaced), "spaced rules"),
		skillExchange("p", "run_python", `{"code":"open('skills/other one/SKILL.md')"}`, "ok"),
		fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), msgs)
	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	out2 := e.forceCompactMessageHistory(context.Background(), grown)
	got := parseSkillReattachBlock(msgText(out2[1]))
	if len(got) != 2 || got[0].path != spaced || got[0].text != "spaced rules" || got[1].path != "skills/other one/SKILL.md" || got[1].text != "" {
		t.Fatalf("spaced skill names must survive two compactions: %+v", got)
	}
}

func TestSkillReattachBlock_StaysWithinBudgetWithManyRereads(t *testing.T) {
	// Many skills read only by compound commands: each is a re-read line, and
	// the block as a whole must stay within the budget, counting the rest.
	paths := make([]string, 0, 400)
	for i := range 400 {
		paths = append(paths, "skills/skill-"+strings.Repeat("x", 20)+"-"+string(rune('a'+i%26))+string(rune('a'+i/26))+"/SKILL.md")
	}
	msgs := skillExchange("many", "bash", bashInput("wc -c "+strings.Join(paths, " ")), bashOutput(0, "counts"))
	budget := 4096
	block := renderSkillReattachBlock(skillFilesToReattach(msgs, nil, budget))
	if len(block) > budget {
		t.Fatalf("block is %d bytes, budget %d", len(block), budget)
	}
	if !strings.Contains(block, "more skill files read earlier did not fit here") {
		t.Fatal("files past the budget must be counted in the aggregate line")
	}
	// The newest are the ones named, and the block still parses.
	got := parseSkillReattachBlock("summary" + block)
	if len(got) < 2 || got[len(got)-2].path != paths[len(paths)-1] {
		t.Fatalf("newest re-read lines must be kept: %d parsed", len(got))
	}
	if last := got[len(got)-1]; last.path != "" || last.carriedOmitted != len(paths)-(len(got)-1) {
		t.Fatalf("the aggregate line must count every file not named: %+v", last)
	}
}

func TestCompaction_OmittedSkillCountCarriesForward(t *testing.T) {
	// So many skills read by one compound command that most only fit in the
	// aggregate line: the count must survive the next compaction.
	paths := make([]string, 0, 3000)
	for i := range 3000 {
		paths = append(paths, "skills/skill-"+strings.Repeat("x", 20)+"-"+string(rune('a'+i%26))+string(rune('a'+(i/26)%26))+string(rune('a'+i/676))+"/SKILL.md")
	}
	e := newMockEngine(t, windowModel(65536))
	msgs := skillHistory(skillHead("HEAD"),
		skillExchange("many", "bash", bashInput("wc -c "+strings.Join(paths, " ")), bashOutput(0, "counts")),
		fillerMessages(30, 8))
	out := e.forceCompactMessageHistory(context.Background(), msgs)
	first := msgText(out[1])
	if !strings.Contains(first, "more skill files read earlier did not fit here") {
		t.Fatal("expected an aggregate line on the first compaction")
	}
	grown := append(append([]fantasy.Message(nil), out...), fillerMessages(30, 8)...)
	out2 := e.forceCompactMessageHistory(context.Background(), grown)
	second := msgText(out2[1])
	if !strings.Contains(second, "more skill files read earlier did not fit here") {
		t.Fatalf("the aggregate line was lost on the second compaction")
	}
	total := func(text string) int {
		n := 0
		for _, c := range parseSkillReattachBlock(text) {
			if c.path == "" {
				n += c.carriedOmitted
			} else {
				n++
			}
		}
		return n
	}
	if total(first) != len(paths) || total(second) != len(paths) {
		t.Fatalf("every file must stay named or counted: first %d, second %d, want %d", total(first), total(second), len(paths))
	}
}

// TestSkillReattachBlock_OmittedLineAgreesWithCount: the aggregate line says
// "1 more skill file" at 1 (QA #2102), and a summary stored before that, whose
// line read "1 more skill files" for every count, still parses, so the count
// it carries is not lost at the next compaction.
func TestSkillReattachBlock_OmittedLineAgreesWithCount(t *testing.T) {
	const rest = " read earlier did not fit here. Check the skill list in your instructions and read again any you are still following."
	for n, want := range map[int]string{1: "- 1 more skill file" + rest, 2: "- 2 more skill files" + rest} {
		if got := skillOmittedLine(n); got != want {
			t.Errorf("skillOmittedLine(%d) = %q, want %q", n, got, want)
		}
	}

	carried := func(t *testing.T, block string) int {
		t.Helper()
		got := parseSkillReattachBlock("summary" + block)
		if len(got) != 2 || got[0].path != testSkillPath || got[1].path != "" {
			t.Fatalf("parsed %+v, want the re-read line and the aggregate line", got)
		}
		return got[1].carriedOmitted
	}
	for _, n := range []int{1, 2, 37} {
		block := renderSkillReattachBlock([]skillFileCopy{{path: testSkillPath}, {carriedOmitted: n}})
		if got := carried(t, block); got != n {
			t.Errorf("n=%d: the aggregate line parsed as %d", n, got)
		}
	}

	// The block as it was stored before the line agreed with 1, with its
	// trailer counting its own (one byte longer) text.
	block := renderSkillReattachBlock([]skillFileCopy{{path: testSkillPath}, {carriedOmitted: 1}})
	body := block[:strings.LastIndex(block, skillTrailerOpen)]
	stored := strings.Replace(body, "\n- 1 more skill file"+rest+"\n", "\n- 1 more skill files"+rest+"\n", 1)
	if stored == body {
		t.Fatal("the rendered block holds no aggregate line for 1")
	}
	stored += skillTrailerOpen + strconv.Itoa(len(stored)) + skillTrailerTail
	if got := carried(t, stored); got != 1 {
		t.Fatalf("the stored line \"1 more skill files\" parsed as %d, want 1", got)
	}
	// The next compaction writes it in the words that agree with 1.
	again := renderSkillReattachBlock(parseSkillReattachBlock("summary" + stored))
	if !strings.Contains(again, "\n- 1 more skill file read earlier") {
		t.Errorf("re-rendered block:\n%s", again)
	}
}
