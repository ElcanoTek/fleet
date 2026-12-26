package agentcore

// Skill instructions kept through compaction.
//
// A skill reaches the model the moment it reads skills/<name>/SKILL.md (or a
// user's user-skills/<name>/SKILL.md): the instructions are a tool result in
// the middle of the history (docs/SKILLS.md, level 2). Compaction keeps only
// the pinned head and the recent tail verbatim, so a long turn that compacts
// after the read used to drop the skill's text and keep a summary that only
// named the skill. The run then carried on from the model's own idea of the
// task: a Choozle deal-quality-check turn (chat 68c1a6fe, 2026-12-01) compacted
// twice after its last read of the skill, wrote its files with the wrong
// labels, layout and scoring, and still told the user it had followed the
// skill.
//
// So every compaction appends to its summary the full text of each skill file
// the summarized-away messages read, and carries forward the copies an earlier
// summary held. The copies ride in the summary message itself, so the persisted
// CompactionRecord replays them (a resumed turn and later turns see what the
// model saw) and a later compaction finds them in the summary it drops.
//
// A copy is taken only from text that is the whole file: a view_file of the
// path from offset 0 that the tool did not cut, or a bash command that is only
// `cat <path>` and succeeded. Any other read of a skill file (a compound bash
// command, run_python, a paged view_file, a result the output limit or an
// elision shortened) is kept as a note naming the file and telling the model
// to read it again, never as a partial copy that would look complete.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/plural"
)

const (
	// skillReattachMarker opens the block appended to a compaction summary.
	skillReattachMarker = "[skill instructions kept through compaction]"
	// skillCopyBegin / skillCopyEnd frame one skill file's text inside the
	// block: a header line with the path and the text's length in bytes, and
	// an end line the model reads (see renderSkillReattachBlock).
	skillCopyBegin = "----- BEGIN SKILL FILE "
	skillCopyEnd   = "----- END SKILL FILE "
	skillCopyTail  = " -----"
	// skillRereadPrefix opens the line for a skill file whose text could not
	// be kept.
	skillRereadPrefix = "- Read again before you continue: "

	// maxReattachedSkillBytes caps one skill file's kept text; a longer file
	// is kept as a re-read note. A SKILL.md is meant to be a page or two
	// (docs/SKILLS.md); the largest on the estate is under 30 KB.
	maxReattachedSkillBytes = 64 << 10
	// maxReattachedSkillsBytes caps the kept text of all skill files in one
	// summary, newest first; the rest are kept as re-read notes. A smaller
	// model gets less (skillReattachBudget).
	maxReattachedSkillsBytes = 128 << 10
	// skillReattachWindowShare is the share of the active model's context
	// window the kept skill text may take, so a compaction meant to relieve
	// pressure never refills the window with skill text.
	skillReattachWindowShare = 0.10
	// skillReattachBytesPerToken sizes that share in bytes, low on purpose:
	// text that is not English costs more tokens per byte.
	skillReattachBytesPerToken = 3
	// maxReattachedSkills caps how many skill files one summary keeps the text
	// of, newest first; the rest are named as re-read notes, which do not
	// count toward it.
	maxReattachedSkills = 8
)

// skillFilePattern finds a skill file path as the roster names it, relative to
// the conversation workspace: skills/<dir>/SKILL.md (the bundle's skills,
// linked into the workspace) or user-skills/<dir>/SKILL.md, optionally after
// "./". <dir> is any one path segment without whitespace or quotes: the bundle
// loader admits any directory name (an unusual one only draws a warning), so
// this matches what the roster can advertise rather than the naming standard.
// A name with whitespace is found when quoted (quotedSkillPaths) or given to
// view_file. Only the workspace's own skill roots count: the character before
// the path must not continue a path, so repo/skills/x/SKILL.md (some other
// file that happens to be named like a skill), ../skills/x/SKILL.md and
// my-skills/x/SKILL.md are not skills, and neither is an absolute path. The
// character after it must not continue the path either (SKILL.md.bak); that
// check is in skillFilePaths, because RE2 has no lookahead and a consumed
// trailing character would hide the next path's leading one.
var skillFilePattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])(?:\./)?((?:user-)?skills/[^/\s"'` + "`" + `\\]+/SKILL\.md)`)

// exactSkillPathPattern is a whole string that is one workspace skill path.
var exactSkillPathPattern = regexp.MustCompile(`^(?:\./)?((?:user-)?skills/([^/]+)/SKILL\.md)$`)

// quotedStringPattern finds single- or double-quoted strings on one line.
var quotedStringPattern = regexp.MustCompile(`'([^'\n]*)'|"([^"\n]*)"`)

// exactSkillPath is s as a workspace skill path when the whole of s is one.
func exactSkillPath(s string) (string, bool) {
	m := exactSkillPathPattern.FindStringSubmatch(s)
	if m == nil || m[2] == "." || m[2] == ".." {
		return "", false
	}
	return m[1], true
}

// plainCatPattern matches a bash command that only prints one file.
var plainCatPattern = regexp.MustCompile(`^\s*cat\s+(?:'([^']+)'|"([^"]+)"|(\S+))\s*;?\s*$`)

// truncationMarkers are the texts the tool layer puts in a result it cut,
// paged or replaced with a preview (tool_output_limit.go, checkpoint_elision.go,
// tools/fs.go view_file). A result carrying one is never kept as a full copy.
var truncationMarkers = []string{
	"[tool output truncated]",
	`"_fleet_envelope"`,
	"…[omitted]…",
	"... (reading limit of ",
	"... (showing lines ",
	"was partially returned",
	"This earlier result was shortened to save context",
}

// skillFileCopy is one skill file a run read: its path and, when the read
// returned the whole file, its text.
type skillFileCopy struct {
	path string
	text string // empty: the text could not be kept; the model must re-read
	// omitted: past the budget even as a re-read line; the block counts it in
	// one aggregate line instead of naming it.
	omitted bool
	// carriedOmitted, on an entry with no path, is the count an earlier
	// block's aggregate line gave: files no block names any more, which every
	// later block keeps counting.
	carriedOmitted int
}

// skillFilePaths returns the skill file paths s mentions, in order, each once.
func skillFilePaths(s string) []string {
	if !strings.Contains(s, "SKILL.md") {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, m := range skillFilePattern.FindAllStringSubmatchIndex(s, -1) {
		if end := m[3]; end < len(s) && isPathByte(s[end]) {
			continue
		}
		if p, ok := exactSkillPath(s[m[2]:m[3]]); ok {
			add(p)
		}
	}
	// A quoted argument may hold a name with whitespace the pattern cannot.
	for _, m := range quotedStringPattern.FindAllStringSubmatch(s, -1) {
		if p, ok := exactSkillPath(m[1] + m[2]); ok {
			add(p)
		}
	}
	return out
}

// isPathByte reports whether c can continue a file path.
func isPathByte(c byte) bool {
	return c == '.' || c == '_' || c == '-' || c == '/' ||
		(c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// skillFileReads returns the skill files a tool call reads, with the text when
// result is the whole file. Only file reads count: view_file, bash and
// run_python. Other tools that name a skill file (propose_skill drafting an
// edit, say) do not put its instructions in front of the model.
func skillFileReads(call fantasy.ToolCallPart, result fantasy.ToolResultOutputContent) []skillFileCopy {
	switch call.ToolName {
	case "view_file":
		var in struct {
			Path      string `json:"path"`
			Offset    int64  `json:"offset"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if json.Unmarshal([]byte(call.Input), &in) != nil {
			return nil
		}
		path, ok := exactSkillPath(in.Path)
		if !ok {
			return nil
		}
		c := skillFileCopy{path: path}
		if in.Offset == 0 && in.StartLine == 0 && in.EndLine == 0 {
			if text, ok := wholeResultText(result); ok {
				if i := strings.LastIndex(text, "\n\n(file metadata: sha256="); i >= 0 {
					text = text[:i]
				}
				c.text = text
			}
		}
		return []skillFileCopy{c}
	case toolNameBash:
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal([]byte(call.Input), &in) != nil {
			return nil
		}
		paths := skillFilePaths(in.Command)
		if len(paths) == 0 {
			return nil
		}
		out := make([]skillFileCopy, len(paths))
		for i, p := range paths {
			out[i] = skillFileCopy{path: p}
		}
		if len(paths) == 1 && isPlainCatOf(in.Command, paths[0]) {
			out[0].text = bashStdoutOf(result)
		}
		return out
	case toolNameRunPython:
		var in struct {
			Code string `json:"code"`
		}
		if json.Unmarshal([]byte(call.Input), &in) != nil {
			return nil
		}
		paths := skillFilePaths(in.Code)
		out := make([]skillFileCopy, len(paths))
		for i, p := range paths {
			out[i] = skillFileCopy{path: p}
		}
		return out
	}
	return nil
}

// skillFileReadPaths is the skill files a call reads, from its decoded input.
func skillFileReadPaths(call fantasy.ToolCallPart) []string {
	reads := skillFileReads(call, nil)
	out := make([]string, 0, len(reads))
	for _, c := range reads {
		out = append(out, c.path)
	}
	return out
}

// isSkillFileRead reports whether a call reads a skill file (see
// skillFileReads). Elision keeps such results whole: a skill's instructions
// are what the run is following, not data it can fetch again unprompted.
func isSkillFileRead(call fantasy.ToolCallPart) bool {
	switch call.ToolName {
	case "view_file", toolNameBash, toolNameRunPython:
		return len(skillFileReadPaths(call)) > 0
	}
	return false
}

// isPlainCatOf reports whether command is exactly `cat <path>` (or
// `cat ./<path>`), path being workspace-relative.
func isPlainCatOf(command, path string) bool {
	m := plainCatPattern.FindStringSubmatch(command)
	if m == nil {
		return false
	}
	arg, ok := exactSkillPath(m[1] + m[2] + m[3])
	return ok && arg == path
}

// wholeResultText is a tool result's text when it is a successful, uncut text
// result.
func wholeResultText(output fantasy.ToolResultOutputContent) (string, bool) {
	if output == nil {
		return "", false
	}
	if _, isErr := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](output); isErr {
		return "", false
	}
	text, ok := toolResultOutputText(output)
	if !ok || strings.TrimSpace(text) == "" {
		return "", false
	}
	for _, m := range truncationMarkers {
		if strings.Contains(text, m) {
			return "", false
		}
	}
	return text, true
}

// bashStdoutOf is a bash result's stdout when the command succeeded and the
// result was not cut; "" otherwise.
func bashStdoutOf(output fantasy.ToolResultOutputContent) string {
	text, ok := wholeResultText(output)
	if !ok {
		return ""
	}
	var res struct {
		ExitCode *int   `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Error    string `json:"error"`
	}
	if json.Unmarshal([]byte(text), &res) != nil || res.ExitCode == nil || *res.ExitCode != 0 || res.Error != "" {
		return ""
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return ""
	}
	return res.Stdout
}

// skillFileCopiesIn returns the skill files messages read or carried, oldest
// first: each tool call that read one (with its result), and each copy or
// re-read note in an earlier compaction summary's block.
func skillFileCopiesIn(messages []fantasy.Message) []skillFileCopy {
	var out []skillFileCopy
	for mi, m := range messages {
		for pi, part := range m.Content {
			if tp, ok := fantasy.AsMessagePart[fantasy.TextPart](part); ok && m.Role == fantasy.MessageRoleUser {
				out = append(out, parseSkillReattachBlock(tp.Text)...)
				continue
			}
			p, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				continue
			}
			call, found := callBefore(messages, mi, pi, p.ToolCallID)
			if !found {
				continue
			}
			out = append(out, skillFileReads(call, p.Output)...)
		}
	}
	return out
}

// skillReattachBudget is how many bytes of skill text one summary may carry
// for a run on model: skillReattachWindowShare of its context window, at most
// maxReattachedSkillsBytes. On a 64K-token window that is about 19 KB; from
// a 450K-token window up, the fixed cap.
func skillReattachBudget(model fantasy.LanguageModel) int {
	window := contextWindowForActiveModel(model)
	return min(maxReattachedSkillsBytes, int(float64(window)*skillReattachWindowShare)*skillReattachBytesPerToken)
}

// skillFilesToReattach picks what a compaction summary keeps: the skill files
// the dropped messages read or carried, newest copy of each, minus files the
// kept messages still show in full. Within the caps (newest first) a file
// keeps its text; every file past them is still named, as a re-read note, so
// no skill the run was following drops out of the summary.
func skillFilesToReattach(dropped, kept []fantasy.Message, budget int) []skillFileCopy {
	all := skillFileCopiesIn(dropped)
	if len(all) == 0 {
		return nil
	}
	shown := map[string]bool{}
	for _, c := range skillFileCopiesIn(kept) {
		if c.text != "" {
			shown[c.path] = true
		}
	}
	// Newest first, one entry per path. A newer read without text does not
	// erase an older full copy: the copy is still the file as last seen whole.
	var order []string
	byPath := map[string]skillFileCopy{}
	carried := 0
	for i := len(all) - 1; i >= 0; i-- {
		c := all[i]
		if c.path == "" {
			carried += c.carriedOmitted
			continue
		}
		if shown[c.path] {
			continue
		}
		prev, seen := byPath[c.path]
		if !seen {
			order = append(order, c.path)
			byPath[c.path] = c
			continue
		}
		if prev.text == "" && c.text != "" {
			byPath[c.path] = c
		}
	}
	// Everything the block writes is paid from budget, framing included, so
	// the block as a whole stays within it: newest first, a full copy when it
	// fits (only copies count toward maxReattachedSkills, so notes never take
	// a copy's slot), else a re-read line when that fits, else the file is
	// only counted in the block's one aggregate line.
	budget -= skillBlockOverhead
	out := make([]skillFileCopy, 0, len(order))
	full := 0
	for _, p := range order {
		c := byPath[p]
		if c.text != "" && (full >= maxReattachedSkills || len(c.text) > maxReattachedSkillBytes || skillCopyCost(c.path, len(c.text)) > budget) {
			c.text = ""
		}
		switch {
		case c.text != "":
			full++
			budget -= skillCopyCost(c.path, len(c.text))
		case skillRereadCost(c.path) <= budget:
			budget -= skillRereadCost(c.path)
		default:
			c.omitted = true
		}
		out = append(out, c)
	}
	// Oldest first in the block, as the model read them.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if carried > 0 {
		out = append(out, skillFileCopy{carriedOmitted: carried})
	}
	return out
}

// The block's framing is length-delimited, never sentinel-delimited, because
// a skill file is arbitrary text: it may quote the block's own marker or a
// fence line. The block ends with a trailer giving its own length in bytes,
// so a parser finds its start from the end of the text (a marker the summary
// or a skill quotes is never mistaken for it), and each copy's header gives
// the copy's length, so its body is read by count, not by searching for an
// end line. The END line after each body is a cue for the model; the parser
// only checks it is where the count says.
const (
	skillReattachIntro = " Earlier in this conversation you read the skill files below, and the messages that showed them were summarized away. " +
		"Their instructions still apply to the work they cover. Follow them as written: where the summary above differs from them, the skill file wins. " +
		"Do not say you followed a skill unless you are following the text below. " +
		"Where a file's text could not be kept here, a line says so: read that file again with view_file before you continue the work it governs.\n"
	skillTrailerOpen = "\n[end of kept skill instructions: "
	skillTrailerTail = " bytes]"
)

// skillOmittedLine is the aggregate line for n files past the budget: "- 1
// more skill file read earlier …", "- 2 more skill files read earlier …".
func skillOmittedLine(n int) string {
	return fmt.Sprintf("- %s read earlier did not fit here. Check the skill list in your instructions and read again any you are still following.", plural.Count(n, "more skill file", "more skill files"))
}

// skillOmittedLineAnyCount is the aggregate line as it was written for every
// count before it agreed with 1 (QA #2102): "- 1 more skill files read
// earlier …". A summary is stored with the conversation and its block is
// parsed again at the next compaction, so the parser still accepts it; the
// block it writes then uses skillOmittedLine.
func skillOmittedLineAnyCount(n int) string {
	return fmt.Sprintf("- %d more skill files read earlier did not fit here. Check the skill list in your instructions and read again any you are still following.", n)
}

// skillBlockOverhead is the block's fixed text, paid before any entry: the
// marker, the intro, an aggregate line and the trailer.
var skillBlockOverhead = len("\n\n"+skillReattachMarker+skillReattachIntro) + len(skillOmittedLine(1_000_000)) + 2 + len(skillTrailerOpen) + 12 + len(skillTrailerTail)

// skillCopyCost is the bytes a copy of n bytes of path's text adds to the block.
func skillCopyCost(path string, n int) int {
	return len(skillCopyHeader(path, n)) + n + len(skillCopyEnd) + len(path) + len(skillCopyTail) + 3
}

// skillRereadCost is the bytes a re-read line for path adds to the block.
func skillRereadCost(path string) int { return len(skillRereadPrefix) + len(path) + 2 }

// skillCopyHeader is the line before a copy: its path and its length.
func skillCopyHeader(path string, n int) string {
	return fmt.Sprintf("%s%s (%d bytes)%s", skillCopyBegin, path, n, skillCopyTail)
}

// renderSkillReattachBlock is the block appended to a compaction summary; ""
// when there is nothing to keep.
func renderSkillReattachBlock(copies []skillFileCopy) string {
	if len(copies) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n")
	b.WriteString(skillReattachMarker)
	b.WriteString(skillReattachIntro)
	// One entry per file, in the order read: a copy or a re-read line. The
	// order is what the next compaction reads recency from, so re-read lines
	// stay in sequence rather than trailing the copies. Files past the budget
	// are only counted, in one line after the entries (the parser stops there).
	omitted := 0
	for _, c := range copies {
		if c.path == "" {
			omitted += c.carriedOmitted
			continue
		}
		if c.omitted {
			omitted++
			continue
		}
		if c.text == "" {
			fmt.Fprintf(&b, "\n%s%s\n", skillRereadPrefix, c.path)
			continue
		}
		fmt.Fprintf(&b, "\n%s\n%s\n%s%s%s\n", skillCopyHeader(c.path, len(c.text)), c.text, skillCopyEnd, c.path, skillCopyTail)
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "\n%s\n", skillOmittedLine(omitted))
	}
	fmt.Fprintf(&b, "%s%d%s", skillTrailerOpen, b.Len(), skillTrailerTail)
	return b.String()
}

// findSkillReattachBlock locates the block at the end of text: start is where
// its "\n\n"+marker begins and end where its trailer begins. ok is false when
// text does not end with a well-formed block.
func findSkillReattachBlock(text string) (start, end int, ok bool) {
	body := strings.TrimRight(text, " \t\r\n")
	if !strings.HasSuffix(body, skillTrailerTail) {
		return 0, 0, false
	}
	open := strings.LastIndex(body, skillTrailerOpen)
	if open < 0 {
		return 0, 0, false
	}
	n, err := strconv.Atoi(body[open+len(skillTrailerOpen) : len(body)-len(skillTrailerTail)])
	if err != nil || n <= 0 || n > open {
		return 0, 0, false
	}
	start = open - n
	if !strings.HasPrefix(body[start:], "\n\n"+skillReattachMarker+skillReattachIntro) {
		return 0, 0, false
	}
	return start, open, true
}

// parseSkillReattachBlock recovers the copies and re-read notes of the block
// at the end of an earlier summary's text, oldest first; nil when text has no
// well-formed block. Bodies are read by their header's byte count, so nothing
// inside a skill file can end or hide a copy.
func parseSkillReattachBlock(text string) []skillFileCopy {
	start, end, ok := findSkillReattachBlock(text)
	if !ok {
		return nil
	}
	region := text[start+len("\n\n"+skillReattachMarker+skillReattachIntro) : end]
	var out []skillFileCopy
	for {
		if line, ok := strings.CutPrefix(region, "\n"+skillRereadPrefix); ok {
			nl := strings.IndexByte(line, '\n')
			if nl < 0 {
				return out
			}
			if _, ok := exactSkillPath(line[:nl]); !ok {
				return out
			}
			out = append(out, skillFileCopy{path: line[:nl]})
			region = line[nl+1:]
			continue
		}
		if !strings.HasPrefix(region, "\n"+skillCopyBegin) {
			// "file" is how both forms of the line begin after the count.
			var n int
			if _, err := fmt.Sscanf(region, "\n- %d more skill file", &n); err == nil && n > 0 &&
				(strings.HasPrefix(region, "\n"+skillOmittedLine(n)+"\n") ||
					strings.HasPrefix(region, "\n"+skillOmittedLineAnyCount(n)+"\n")) {
				out = append(out, skillFileCopy{carriedOmitted: n})
			}
			return out
		}
		nl := strings.IndexByte(region[1:], '\n')
		if nl < 0 {
			return out
		}
		header := region[1 : 1+nl]
		rest := strings.TrimSuffix(strings.TrimPrefix(header, skillCopyBegin), skillCopyTail)
		sp := strings.LastIndex(rest, " (")
		if sp < 0 || !strings.HasSuffix(rest, " bytes)") {
			return out
		}
		path := rest[:sp]
		n, err := strconv.Atoi(rest[sp+2 : len(rest)-len(" bytes)")])
		bodyStart := 1 + nl + 1
		if _, ok := exactSkillPath(path); err != nil || n <= 0 || bodyStart+n > len(region) || !ok {
			return out
		}
		endLine := "\n" + skillCopyEnd + path + skillCopyTail + "\n"
		if !strings.HasPrefix(region[bodyStart+n:], endLine) {
			return out
		}
		out = append(out, skillFileCopy{path: path, text: region[bodyStart : bodyStart+n]})
		region = region[bodyStart+n+len(endLine):]
	}
}

// stripSkillReattachBlock replaces the block at the end of a summary's text
// with a line that names the files, so the summarizer neither pays for nor
// restates text that is attached again after its summary. Text without a
// well-formed block is returned as it is.
func stripSkillReattachBlock(text string) string {
	start, _, ok := findSkillReattachBlock(text)
	if !ok {
		return text
	}
	copies := parseSkillReattachBlock(text)
	paths := make([]string, 0, len(copies)+1)
	for _, c := range copies {
		if c.path == "" {
			paths = append(paths, fmt.Sprintf("%d more not named", c.carriedOmitted))
			continue
		}
		paths = append(paths, c.path)
	}
	return strings.TrimRight(text[:start], "\n") + "\n\n(Skill files attached again after the new summary: " + strings.Join(paths, ", ") + ")"
}

// keptSkillPaths names the skill files a summary's block carries in full; the
// CompactionRecord and the fleet.context_compacted event report them so the
// chat can say which skills survived.
func keptSkillPaths(summaryText string) []string {
	var out []string
	for _, c := range parseSkillReattachBlock(summaryText) {
		if c.text != "" {
			out = append(out, c.path)
		}
	}
	return out
}

// withSkillsReattached appends the block for dropped (minus what kept still
// shows), within budget bytes of skill text, to summary. The summary stays one user text message.
func withSkillsReattached(summary fantasy.Message, dropped, kept []fantasy.Message, budget int) fantasy.Message {
	block := renderSkillReattachBlock(skillFilesToReattach(dropped, kept, budget))
	if block == "" {
		return summary
	}
	return fantasy.NewUserMessage(strings.TrimRight(messageText(summary), "\n") + block)
}

// withoutSkillReattachBlocks is messages with each earlier summary's block
// replaced by stripSkillReattachBlock's one line, for the summarizer's input.
// Copies only the messages it changes.
func withoutSkillReattachBlocks(messages []fantasy.Message) []fantasy.Message {
	var out []fantasy.Message
	for i, m := range messages {
		if m.Role != fantasy.MessageRoleUser {
			continue
		}
		for pi, part := range m.Content {
			tp, ok := fantasy.AsMessagePart[fantasy.TextPart](part)
			if !ok {
				continue
			}
			stripped := stripSkillReattachBlock(tp.Text)
			if stripped == tp.Text {
				continue
			}
			if out == nil {
				out = append([]fantasy.Message(nil), messages...)
			}
			parts := append([]fantasy.MessagePart(nil), out[i].Content...)
			tp.Text = stripped
			parts[pi] = tp
			out[i].Content = parts
		}
	}
	if out == nil {
		return messages
	}
	return out
}

// skillReattachTokens estimates the tokens of the skill text a compaction of
// dropped would attach to its summary, given kept: the block it would
// actually render, so a copy kept no longer needs (the kept part shows a newer
// read) is not counted. That text comes straight back, so it frees nothing.
func skillReattachTokens(dropped, kept []fantasy.Message, budget int) int {
	block := renderSkillReattachBlock(skillFilesToReattach(dropped, kept, budget))
	if block == "" {
		return 0
	}
	return estimateMessageTokens(fantasy.NewUserMessage(block))
}
