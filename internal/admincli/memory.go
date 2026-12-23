package admincli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/store"
)

// cmdMemory implements `fleet memory`: looking after everyone's personal
// memories from the host (ADR-0130, docs/MEMORY.md). Everything goes straight
// to the database, so it works with the server running or stopped; a turn
// reads the memories when it starts. Every subcommand that changes something
// only says what it would do until it is given --apply.
func cmdMemory(argv []string) int {
	if len(argv) == 0 {
		fmt.Fprint(os.Stderr, memoryUsage)
		return 1
	}
	out := os.Stdout
	switch argv[0] {
	case "summary":
		return memorySummary(argv[1:], out)
	case "list", "ls":
		return memoryList(argv[1:], out)
	case "common":
		return memoryCommon(argv[1:], out)
	case "purge-proposals":
		return memoryPurge(argv[1:], out)
	case store.AdminMemoryRetire, store.AdminMemoryRestore, store.AdminMemoryDelete:
		return memoryChange(argv[0], argv[1:], out)
	case "edit":
		return memoryEdit(argv[1:], out)
	case "promote-to-project":
		return memoryPromote(argv[1:], out)
	case "allow-team-chats":
		return memoryAllowTeamChats(argv[1:], out)
	case "-h", "--help", "help":
		fmt.Fprint(os.Stderr, memoryUsage)
		return 0
	default:
		return errf(1, "unknown memory subcommand %q\n\n%s", argv[0], memoryUsage)
	}
}

const memoryUsage = `fleet memory — look after people's personal memories (ADR-0130, docs/MEMORY.md)

Read:
  fleet memory summary          [--user EMAIL] [--json]   (counts per person and in total)
  fleet memory list             [--user EMAIL] [--status active|proposed|expired|retired|all] [--origin auto|tool|manual]
                                [--kind KIND] [--search TEXT] [--limit 50] [--json]
  fleet memory common           [--min-users 2] [--kind KIND] [--markdown | --json]
                                                          (what several people have saved, most people first;
                                                           --markdown: one bullet each, for a persona or system prompt)

Change (each only shows what it would do, until --apply):
  fleet memory purge-proposals  [--user EMAIL] [--origin auto|tool|all] [--older-than 30d] [--record-dismissals]
                                                          (delete unanswered suggestions; --origin defaults to auto)
  fleet memory retire           (--id ID... | --expired [--user EMAIL])
  fleet memory restore          --id ID...
  fleet memory delete           --id ID...                (gone for good; retire keeps a record)
  fleet memory edit             --id ID [--content TEXT] [--kind KIND] [--pin=true|false] [--team-chats=true|false] [--clear-expiry]
  fleet memory promote-to-project --id ID --project-id PID [--retire-source]
                                                          (copy it into the project's Team learnings)
  fleet memory allow-team-chats (--user EMAIL | --all-users)
                                                          (let team chats use every active memory of theirs)
  These also take --json, --reason TEXT and --as WHO.

KIND is fact, preference, identity, constraint or context. An id may be shortened to its first 8
characters; --id takes several, separated by spaces or commas, and may be repeated. A list that
names an unknown id changes nothing.

Without --record-dismissals, a purged suggestion may be suggested again when its user says the same
thing. An applied change is recorded in chat.admin_actions (fleet chats actions) as --as, default
<unix user>@<host>: whose memories and their ids, not the text. The people are not told.
Team learnings belong to their project and are not listed or changed here.
`

// memoryStore is what `fleet memory` needs from the store.
type memoryStore interface {
	GetUser(ctx context.Context, email string) (*store.User, error)
	AdminMemorySummary(ctx context.Context, user string) (store.AdminMemorySummary, error)
	AdminListMemories(ctx context.Context, f store.AdminMemoryFilter) ([]store.AdminMemory, int, error)
	AdminCommonMemories(ctx context.Context, minUsers int, kind string) ([]store.AdminMemoryCluster, error)
	AdminPurgeMemoryProposals(ctx context.Context, a store.AdminActor, p store.AdminMemoryPurge, apply bool) ([]store.AdminMemory, error)
	AdminChangeMemories(ctx context.Context, a store.AdminActor, action string, ids []string, reason string, apply bool) ([]store.AdminMemoryChange, error)
	AdminRetireExpired(ctx context.Context, a store.AdminActor, user, reason string, apply bool) ([]store.AdminMemoryChange, error)
	AdminEditMemory(ctx context.Context, a store.AdminActor, id string, patch store.MemoryPatch, reason string, apply bool) (before, after store.AdminMemory, err error)
	AdminPromoteMemory(ctx context.Context, a store.AdminActor, id, projectID string, retireSource bool, reason string, apply bool) (store.AdminMemoryPromotion, error)
	AdminAllowTeamChats(ctx context.Context, a store.AdminActor, user, reason string, apply bool) ([]store.AdminTeamChatsUser, error)
}

// openMemoryStore is swapped by tests.
var openMemoryStore = func(dbURL string) (memoryStore, func(), int) {
	st, code := openChatStore(dbURL)
	if st == nil {
		return nil, func() {}, code
	}
	return st, func() { _ = st.Close() }, 0
}

// memoryFlags is a subcommand's flag set with the flags they share.
type memoryFlags struct {
	*flag.FlagSet
	dbURL  *string
	asJSON *bool
	// A changing subcommand's; nil on the others.
	apply      *bool
	reason, as *string
}

func newMemoryFlags(name string, changes bool) memoryFlags {
	f := memoryFlags{FlagSet: flag.NewFlagSet("memory "+name, flag.ContinueOnError)}
	f.dbURL = f.String("database-url", "", "Fleet Postgres DSN")
	f.asJSON = f.Bool("json", false, "JSON output")
	if changes {
		f.apply = f.Bool("apply", false, "make the change (without it, only show what would change)")
		f.reason = f.String("reason", "", "why, for the record of admin changes")
		f.as = f.String("as", "", "who the change is recorded as (default <unix user>@<host>)")
	}
	return f
}

// parse refuses a leftover argument: the flags after it were not read, and a
// filter among them would have been ignored.
func (f memoryFlags) parse(argv []string) bool {
	if err := f.Parse(argv); err != nil || !f.userOK() {
		return false
	}
	if f.NArg() > 0 {
		errf(1, "unexpected argument %q", f.Arg(0))
		return false
	}
	return true
}

// userOK refuses an empty --user, which would mean everyone: a script whose
// variable is unset must not change everybody's memories.
func (f memoryFlags) userOK() bool {
	ok := true
	f.Visit(func(fl *flag.Flag) {
		if fl.Name == "user" && strings.TrimSpace(fl.Value.String()) == "" {
			ok = false
			errf(1, "--user is empty; leave it out to mean everyone")
		}
	})
	return ok
}

// idList is --id: repeatable, and several separated by commas.
type idList []string

func (l *idList) String() string { return strings.Join(*l, ",") }

func (l *idList) Set(v string) error {
	for _, id := range strings.Split(v, ",") {
		if id = strings.TrimSpace(id); id != "" {
			*l = append(*l, id)
		}
	}
	return nil
}

// parseIDs is parse for a subcommand with --id, which also takes the ids as
// plain arguments ("--id A B C --apply"). Flags after them are still read.
func (f memoryFlags) parseIDs(argv []string) ([]string, bool) {
	var ids idList
	f.Var(&ids, "id", "memory id, or its first 8 characters")
	for {
		if err := f.Parse(argv); err != nil {
			return nil, false
		}
		if f.NArg() == 0 {
			return ids, f.userOK()
		}
		_ = ids.Set(f.Arg(0))
		argv = f.Args()[1:]
	}
}

// open connects to the database. A given user must have an account or some
// memories: a typo would otherwise read as someone with nothing to show.
// GetUser finds enabled accounts only, and tidying up after someone whose
// account is off is part of the job.
func (f memoryFlags) open(user string) (memoryStore, func(), int) {
	st, closeFn, code := openMemoryStore(*f.dbURL)
	if st == nil || user == "" {
		return st, closeFn, code
	}
	ctx := context.Background()
	_, err := st.GetUser(ctx, user)
	if errors.Is(err, store.ErrUserNotFound) {
		var total int
		if _, total, err = st.AdminListMemories(ctx, store.AdminMemoryFilter{User: user, Limit: 1}); err == nil && total == 0 {
			closeFn()
			return nil, closeFn, errf(2, "no account %q", user)
		}
	}
	if err != nil {
		closeFn()
		return nil, closeFn, errf(5, "%v", err)
	}
	return st, closeFn, 0
}

func memoryErr(err error) int {
	var refusal *store.AdminMemoryRefusalError
	switch {
	case errors.Is(err, store.ErrMemoryNotFound), errors.Is(err, store.ErrProjectNotFound):
		return errf(2, "%v", err)
	case errors.As(err, &refusal), store.IsInputError(err):
		return errf(1, "%v", err)
	default:
		return errf(5, "%v", err)
	}
}

// memoryDryRun ends a preview's text output.
func memoryDryRun(out io.Writer, apply bool) {
	if !apply {
		fmt.Fprintln(out, "\nDry run: nothing was changed. Run it again with --apply to make the change.")
	}
}

// did is the verb of a line about a change: what happened, or would.
func did(apply bool, done, would string) string {
	if apply {
		return done
	}
	return "Would " + would
}

// memoryText is a memory's text on one line, without the control characters
// that could move an operator's cursor or hide part of it: people wrote it.
func memoryText(s string) string {
	return oneLine(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s))
}

func memoryKindFlag(kind string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k != "" && !store.ValidMemoryKind(k) {
		errf(1, "--kind must be fact, preference, identity, constraint or context")
		return "", false
	}
	return k, true
}

// oneOf is a flag's value among allowed ones, "all" (and unset) being "".
func oneOf(name, value string, allowed ...string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" || v == "all" {
		return "", true
	}
	for _, a := range allowed {
		if v == a {
			return v, true
		}
	}
	errf(1, "--%s must be %s or all", name, strings.Join(allowed, ", "))
	return "", false
}

// parseAge is a duration that may also be in days or weeks: 36h, 30d, 4w.
func parseAge(s string) (time.Duration, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, nil
	}
	unit := map[byte]time.Duration{'d': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[v[len(v)-1]]
	var d time.Duration
	var err error
	if unit != 0 {
		var n int
		n, err = strconv.Atoi(v[:len(v)-1])
		if n > 36500 {
			err = errors.New("too long")
		}
		d = time.Duration(n) * unit
	} else {
		d, err = time.ParseDuration(v)
	}
	if err != nil || d < 0 {
		return 0, fmt.Errorf("--older-than %q: give an age such as 12h, 30d or 4w", s)
	}
	return d, nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "-"
}

func memorySummary(argv []string, out io.Writer) int {
	f := newMemoryFlags("summary", false)
	user := f.String("user", "", "only this person")
	if !f.parse(argv) {
		return 1
	}
	st, closeFn, code := f.open(*user)
	if st == nil {
		return code
	}
	defer closeFn()
	sum, err := st.AdminMemorySummary(context.Background(), *user)
	if err != nil {
		return memoryErr(err)
	}
	if *f.asJSON {
		return writeJSONOut(out, sum)
	}
	row := func(who string, c store.AdminMemoryCounts, over string) []string {
		cells := []string{who}
		for _, n := range []int{c.Active, c.Pinned, c.TeamChats, c.PendingAuto, c.PendingTool, c.Expired, c.Retired} {
			cells = append(cells, strconv.Itoa(n))
		}
		return append(cells, over)
	}
	rows := make([][]string, 0, len(sum.Users)+1)
	for _, u := range sum.Users {
		rows = append(rows, row(u.User, u.AdminMemoryCounts, yesNo(u.OverCap)))
	}
	rows = append(rows, row("TOTAL ("+plural.Count(sum.Totals.Users, "person", "people")+")", sum.Totals.AdminMemoryCounts, strconv.Itoa(sum.Totals.OverCap)))
	header := []string{"USER", "ACTIVE", "PINNED", "TEAM CHATS", "PENDING AUTO", "PENDING TOOL", "EXPIRED", "RETIRED", fmt.Sprintf("OVER %d", sum.InjectionCap)}
	if err := renderTable(out, header, rows); err != nil {
		return errf(1, "%v", err)
	}
	return 0
}

func memoryList(argv []string, out io.Writer) int {
	f := newMemoryFlags("list", false)
	user := f.String("user", "", "only this person's")
	status := f.String("status", store.MemoryStatusActive, "active, proposed, expired, retired or all")
	origin := f.String("origin", "", "who wrote it: auto, tool or manual")
	kind := f.String("kind", "", "fact, preference, identity, constraint or context")
	search := f.String("search", "", "the text contains")
	limit := f.Int("limit", 50, "maximum rows (0 for all)")
	if !f.parse(argv) {
		return 1
	}
	flt := store.AdminMemoryFilter{User: *user, Search: *search, Limit: *limit}
	var ok [3]bool
	flt.Status, ok[0] = oneOf("status", *status, store.MemoryStatusActive, store.MemoryStatusProposed, store.MemoryStatusExpired, store.MemoryStatusRetired)
	flt.Origin, ok[1] = oneOf("origin", *origin, "auto", "tool", "manual")
	flt.Kind, ok[2] = memoryKindFlag(*kind)
	if ok != [3]bool{true, true, true} {
		return 1
	}
	if *limit < 0 {
		return errf(1, "--limit must be 0 or more")
	}
	st, closeFn, code := f.open(*user)
	if st == nil {
		return code
	}
	defer closeFn()
	memories, total, err := st.AdminListMemories(context.Background(), flt)
	if err != nil {
		return memoryErr(err)
	}
	if *f.asJSON {
		return writeJSONOut(out, map[string]any{"total": total, "memories": memories})
	}
	if err := memoryTable(out, memories); err != nil {
		return errf(1, "%v", err)
	}
	if total > len(memories) {
		fmt.Fprintf(out, "\n%d of %d shown (--limit 0 for all)\n", len(memories), total)
	}
	return 0
}

func memoryTable(out io.Writer, memories []store.AdminMemory) error {
	rows := make([][]string, len(memories))
	for i, m := range memories {
		until := "-"
		if m.ValidTo != nil {
			until = fmtTime(*m.ValidTo)
		}
		rows[i] = []string{shortScheduleID(m.ID), m.User, m.Status, m.Kind, m.Origin, yesNo(m.Pinned), yesNo(m.TeamChats),
			until, fmtTime(m.CreatedAt), truncateRunes(memoryText(m.Content), 80)}
	}
	return renderTable(out, []string{"ID", "USER", "STATUS", "KIND", "ORIGIN", "PINNED", "TEAM CHATS", "VALID TO", "CREATED (UTC)", "CONTENT"}, rows)
}

func memoryCommon(argv []string, out io.Writer) int {
	f := newMemoryFlags("common", false)
	minUsers := f.Int("min-users", 2, "how many people must have it")
	kind := f.String("kind", "", "fact, preference, identity, constraint or context")
	markdown := f.Bool("markdown", false, "one Markdown bullet per memory, and nothing else")
	if !f.parse(argv) {
		return 1
	}
	k, ok := memoryKindFlag(*kind)
	if !ok {
		return 1
	}
	if *minUsers < 2 {
		return errf(1, "--min-users must be at least 2")
	}
	if *markdown && *f.asJSON {
		return errf(1, "give --markdown or --json, not both")
	}
	st, closeFn, code := f.open("")
	if st == nil {
		return code
	}
	defer closeFn()
	clusters, err := st.AdminCommonMemories(context.Background(), *minUsers, k)
	if err != nil {
		return memoryErr(err)
	}
	switch {
	case *f.asJSON:
		return writeJSONOut(out, clusters)
	case *markdown:
		for _, c := range clusters {
			fmt.Fprintln(out, "- "+memoryText(c.Content))
		}
		return 0
	case len(clusters) == 0:
		fmt.Fprintf(out, "No active memory is shared by %d or more people.\n", *minUsers)
		return 0
	}
	for i, c := range clusters {
		if i > 0 {
			fmt.Fprintln(out)
		}
		printCluster(out, c)
	}
	return 0
}

// printCluster prints a rule, who has it, and every wording with its ids,
// since a reworded member may not say quite the same.
func printCluster(out io.Writer, c store.AdminMemoryCluster) {
	fmt.Fprintf(out, "%s · %s · %s\n", memoryText(c.Content), strings.Join(c.Kinds, ", "), plural.Count(c.Users, "person", "people"))
	if !c.Exact {
		fmt.Fprintln(out, "  worded differently: read each before you act on them together")
	}
	for _, m := range c.Members {
		line := "  " + shortScheduleID(m.ID) + "  " + m.User
		if !c.Exact {
			line += "  " + truncateRunes(memoryText(m.Content), 100)
		}
		fmt.Fprintln(out, line)
	}
}

func memoryPurge(argv []string, out io.Writer) int {
	f := newMemoryFlags("purge-proposals", true)
	user := f.String("user", "", "only this person's (default: everyone's)")
	origin := f.String("origin", "auto", "auto (found after a turn), tool (suggested in a turn) or all")
	olderThan := f.String("older-than", "", "only suggestions at least this old: 12h, 30d, 4w")
	record := f.Bool("record-dismissals", false, `remember each as if its user had pressed "Don't save", so it is not suggested again`)
	if !f.parse(argv) {
		return 1
	}
	o, ok := oneOf("origin", *origin, "auto", "tool")
	if !ok {
		return 1
	}
	age, err := parseAge(*olderThan)
	if err != nil {
		return errf(1, "%v", err)
	}
	st, closeFn, code := f.open(*user)
	if st == nil {
		return code
	}
	defer closeFn()
	purged, err := st.AdminPurgeMemoryProposals(context.Background(), cliAdminActor(*f.as),
		store.AdminMemoryPurge{User: *user, Origin: o, OlderThan: age, RecordDismissals: *record, Reason: *f.reason}, *f.apply)
	if err != nil {
		return memoryErr(err)
	}
	type count struct {
		User  string `json:"user"`
		Count int    `json:"count"`
	}
	counts := []count{}
	for _, m := range purged { // ordered by person
		if len(counts) == 0 || counts[len(counts)-1].User != m.User {
			counts = append(counts, count{User: m.User})
		}
		counts[len(counts)-1].Count++
	}
	if *f.asJSON {
		return writeJSONOut(out, map[string]any{
			"applied": *f.apply, "record_dismissals": *record, "total": len(purged), "users": counts, "proposals": purged,
		})
	}
	rows := make([][]string, len(counts))
	for i, c := range counts {
		rows[i] = []string{c.User, strconv.Itoa(c.Count)}
	}
	if len(rows) > 0 {
		if err := renderTable(out, []string{"USER", "SUGGESTIONS"}, rows); err != nil {
			return errf(1, "%v", err)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "%s %s from %s", did(*f.apply, "Deleted", "delete"),
		plural.Count(len(purged), "waiting suggestion", "waiting suggestions"), plural.Count(len(counts), "person", "people"))
	if *record {
		fmt.Fprint(out, ", recorded as dismissed")
	}
	fmt.Fprintln(out, ".")
	memoryDryRun(out, *f.apply)
	return 0
}

// memoryChange is retire, restore and delete.
func memoryChange(action string, argv []string, out io.Writer) int {
	f := newMemoryFlags(action, true)
	expired, user := new(bool), new(string)
	if action == store.AdminMemoryRetire {
		f.BoolVar(expired, "expired", false, "every memory past its end date, instead of --id")
		f.StringVar(user, "user", "", "with --expired: only this person's")
	}
	ids, ok := f.parseIDs(argv)
	if !ok {
		return 1
	}
	switch {
	case *expired && len(ids) > 0:
		return errf(1, "give --id or --expired, not both")
	case !*expired && *user != "":
		return errf(1, "--user goes with --expired")
	case !*expired && len(ids) == 0:
		return errf(1, "--id is required: fleet memory %s --id ID...", action)
	}
	st, closeFn, code := f.open(*user)
	if st == nil {
		return code
	}
	defer closeFn()
	ctx, actor := context.Background(), cliAdminActor(*f.as)
	var changes []store.AdminMemoryChange
	var err error
	if *expired {
		changes, err = st.AdminRetireExpired(ctx, actor, *user, *f.reason, *f.apply)
	} else {
		changes, err = st.AdminChangeMemories(ctx, actor, action, ids, *f.reason, *f.apply)
	}
	if err != nil {
		return memoryErr(err)
	}
	var changed []store.AdminMemory
	for _, c := range changes {
		if c.Skipped == "" {
			changed = append(changed, c.AdminMemory)
		}
	}
	if *f.asJSON {
		return writeJSONOut(out, map[string]any{"applied": *f.apply, "action": action, "changed": len(changed), "memories": changes})
	}
	if len(changed) > 0 {
		if err := memoryTable(out, changed); err != nil {
			return errf(1, "%v", err)
		}
		fmt.Fprintln(out)
	}
	for _, c := range changes {
		if c.Skipped != "" {
			fmt.Fprintf(out, "Skipped %s (%s): %s.\n", shortScheduleID(c.ID), c.User, c.Skipped)
		}
	}
	done := map[string]string{store.AdminMemoryRetire: "Retired", store.AdminMemoryRestore: "Restored", store.AdminMemoryDelete: "Deleted"}[action]
	fmt.Fprintf(out, "%s %s.\n", did(*f.apply, done, action), plural.Count(len(changed), "memory", "memories"))
	memoryDryRun(out, *f.apply)
	return 0
}

func memoryEdit(argv []string, out io.Writer) int {
	f := newMemoryFlags("edit", true)
	content := f.String("content", "", "new text")
	kind := f.String("kind", "", "fact, preference, identity, constraint or context")
	pin := f.Bool("pin", false, "--pin=true or --pin=false")
	teamChats := f.Bool("team-chats", false, "--team-chats=true or =false: may its owner's team's chats use it")
	clearExpiry := f.Bool("clear-expiry", false, "remove its end date")
	ids, ok := f.parseIDs(argv)
	if !ok {
		return 1
	}
	if len(ids) != 1 {
		return errf(1, "edit takes exactly one --id (write a flag's value with =, as in --pin=false)")
	}
	k, ok := memoryKindFlag(*kind)
	if !ok {
		return 1
	}
	var patch store.MemoryPatch
	f.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "content":
			patch.Content = content
		case "kind":
			patch.Kind = &k
		case "pin":
			patch.Pinned = pin
		case "team-chats":
			patch.TeamChats = teamChats
		}
	})
	if *clearExpiry {
		patch.ValidTo = new(int64)
	}
	if patch == (store.MemoryPatch{}) {
		return errf(1, "nothing to change: give --content, --kind, --pin, --team-chats or --clear-expiry")
	}
	st, closeFn, code := f.open("")
	if st == nil {
		return code
	}
	defer closeFn()
	before, after, err := st.AdminEditMemory(context.Background(), cliAdminActor(*f.as), ids[0], patch, *f.reason, *f.apply)
	if err != nil {
		return memoryErr(err)
	}
	if *f.asJSON {
		return writeJSONOut(out, map[string]any{"applied": *f.apply, "before": before, "after": after})
	}
	fmt.Fprintf(out, "%s memory %s of %s:\n", did(*f.apply, "Changed", "change"), before.ID, before.User)
	printMemoryDiff(out, before, after)
	memoryDryRun(out, *f.apply)
	return 0
}

func printMemoryDiff(out io.Writer, before, after store.AdminMemory) {
	until := func(m store.AdminMemory) string {
		if m.ValidTo == nil {
			return "none"
		}
		return fmtTime(*m.ValidTo)
	}
	same := true
	for _, d := range [][3]string{
		{"content", memoryText(before.Content), memoryText(after.Content)},
		{"kind", before.Kind, after.Kind},
		{"pinned", strconv.FormatBool(before.Pinned), strconv.FormatBool(after.Pinned)},
		{"team chats", strconv.FormatBool(before.TeamChats), strconv.FormatBool(after.TeamChats)},
		{"end date", until(before), until(after)},
	} {
		if d[1] != d[2] {
			same = false
			fmt.Fprintf(out, "  %s: %s -> %s\n", d[0], d[1], d[2])
		}
	}
	if same {
		fmt.Fprintln(out, "  it already is as you asked")
	}
}

func memoryPromote(argv []string, out io.Writer) int {
	f := newMemoryFlags("promote-to-project", true)
	projectID := f.String("project-id", "", "the project whose Team learnings get the copy")
	retire := f.Bool("retire-source", false, "retire the person's own memory, as replaced by the copy")
	ids, ok := f.parseIDs(argv)
	if !ok {
		return 1
	}
	if len(ids) != 1 || strings.TrimSpace(*projectID) == "" {
		return errf(1, "promote-to-project takes exactly one --id, and --project-id")
	}
	st, closeFn, code := f.open("")
	if st == nil {
		return code
	}
	defer closeFn()
	p, err := st.AdminPromoteMemory(context.Background(), cliAdminActor(*f.as), ids[0], *projectID, *retire, *f.reason, *f.apply)
	if err != nil {
		return memoryErr(err)
	}
	if *f.asJSON {
		return writeJSONOut(out, struct {
			Applied bool `json:"applied"`
			store.AdminMemoryPromotion
		}{*f.apply, p})
	}
	name := memoryText(p.ProjectName)
	fmt.Fprintf(out, "%s: %s\n", p.Source.User, memoryText(p.Source.Content))
	if p.Existing {
		fmt.Fprintf(out, "%q already has this Team learning (%s), so none is added.\n", name, shortScheduleID(p.LearningID))
	} else {
		fmt.Fprintf(out, "%s it to the Team learnings of %q, under %s's name.\n", did(*f.apply, "Copied", "copy"), name, p.Source.User)
	}
	if p.ProjectTeam == "" {
		fmt.Fprintln(out, "That project is not shared with a team: only its owner's chats use its learnings.")
	}
	if p.SourceRetired {
		fmt.Fprintf(out, "%s their own memory %s.\n", did(*f.apply, "Retired", "retire"), shortScheduleID(p.Source.ID))
	}
	memoryDryRun(out, *f.apply)
	return 0
}

func memoryAllowTeamChats(argv []string, out io.Writer) int {
	f := newMemoryFlags("allow-team-chats", true)
	user := f.String("user", "", "this person's memories")
	all := f.Bool("all-users", false, "everyone's memories")
	if !f.parse(argv) {
		return 1
	}
	if (strings.TrimSpace(*user) != "") == *all {
		return errf(1, "give --user EMAIL or --all-users")
	}
	st, closeFn, code := f.open(strings.TrimSpace(*user))
	if st == nil {
		return code
	}
	defer closeFn()
	users, err := st.AdminAllowTeamChats(context.Background(), cliAdminActor(*f.as), *user, *f.reason, *f.apply)
	if err != nil {
		return memoryErr(err)
	}
	total, people := 0, 0
	rows := make([][]string, len(users))
	for i, u := range users {
		total += u.Allowed
		if u.Allowed > 0 {
			people++
		}
		team := memoryText(u.Team)
		if u.Skipped != "" {
			team = "skipped: " + u.Skipped
		}
		rows[i] = []string{u.User, team, strconv.Itoa(u.Allowed), strconv.Itoa(u.Already)}
	}
	if *f.asJSON {
		return writeJSONOut(out, map[string]any{"applied": *f.apply, "allowed": total, "users": users})
	}
	if len(rows) > 0 {
		if err := renderTable(out, []string{"USER", "TEAM", "TO ALLOW", "ALREADY"}, rows); err != nil {
			return errf(1, "%v", err)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "%s %s of %s in team chats.\n", did(*f.apply, "Allowed", "allow"),
		plural.Count(total, "memory", "memories"), plural.Count(people, "person", "people"))
	if total > 0 {
		fmt.Fprintln(out, "In a chat their team can read, the assistant may repeat them in its replies.")
	}
	memoryDryRun(out, *f.apply)
	return 0
}
