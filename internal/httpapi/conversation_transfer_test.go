package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// POST /conversations/{id}/transfer: the owner (or an admin) hands a chat to
// another person. The store test pins what moves; this pins who may ask, what
// each refusal answers, and the reconciliation that follows.
func TestConversationTransferRoute(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())

	st := newScheduleFakeStore()
	st.users["gone@x.com"] = &store.User{Email: "gone@x.com", Enabled: false}
	srv := newDefaultChatServer(t, &fakeEngine{}, st)
	defer srv.StopBackground()
	h := srv.Routes()
	ctx := context.Background()

	const owner, next, mate = "jeanne@elcanotek.com", "client@reklaim.com", "mate@elcanotek.com"
	conv, err := st.CreateConversation(ctx, owner, "Opti workbench", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := st.SetConversationMultiplayer(ctx, owner, conv.ID, true, []string{mate}, nil); err != nil {
		t.Fatalf("SetConversationMultiplayer: %v", err)
	}
	skills := filepath.Join(tools.WorkspaceDirForConversation(conv.ID), userSkillsRoot, "mine")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}

	post := func(reqCtx context.Context, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/transfer", bytes.NewBufferString(body))
		req = req.WithContext(reqCtx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// A participant is not the owner: the same 404 as a chat that is not there.
	if rec := post(asUser(ctx, mate), `{"to_email":"`+next+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("participant transfer = %d, want 404", rec.Code)
	}
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"to themselves":    {`{"to_email":"` + owner + `"}`, http.StatusBadRequest},
		"no target":        {`{}`, http.StatusBadRequest},
		"disabled account": {`{"to_email":"gone@x.com"}`, http.StatusBadRequest},
	} {
		if rec := post(asUser(ctx, owner), tc.body); rec.Code != tc.want {
			t.Errorf("%s = %d, want %d: %s", name, rec.Code, tc.want, rec.Body.String())
		}
	}
	if c, _ := st.Get(ctx, owner, conv.ID); c == nil {
		t.Fatal("a refused transfer moved the chat")
	}

	assertTransferNeedsAnIdleChat(ctx, t, srv, st, conv.ID, owner, next, mate, post)

	// A message the owner submitted just before the transfer was admitted
	// while they still owned the chat, and has not registered its turn yet.
	stale, _ := st.Get(ctx, owner, conv.ID)
	admitted := &steerMailbox{store: st, user: owner, convID: conv.ID}
	refused := func(int, error) { t.Error("the owner's own submission was refused before any transfer") }
	if !srv.revalidateMultiplayerTurnAccess(ctx, owner, stale, admitted, nil, nil, refused) || !admitted.ownerChecked {
		t.Fatal("the owner's submission was not admitted with its ownership epoch")
	}
	// The new owner uploaded a file while they were a participant.
	stash, err := srv.privateWorkspaceStashDir(conv.ID)
	if err != nil {
		t.Fatalf("stash dir: %v", err)
	}
	theirs := filepath.Join(stash, "participants", participantDigest(next), uploadsDir)
	if err := os.MkdirAll(theirs, 0o755); err != nil {
		t.Fatalf("mkdir participant stash: %v", err)
	}
	if err := os.WriteFile(filepath.Join(theirs, "brief.csv"), []byte("a,b\n"), 0o600); err != nil {
		t.Fatalf("write participant attachment: %v", err)
	}

	// A process that died during a participant's turn left the workspace
	// marked as swapped; the transfer puts it back before it moves anything.
	interrupted := filepath.Join(stash, "active-participant")
	if err := os.WriteFile(interrupted, []byte(mate), 0o600); err != nil {
		t.Fatalf("write the interrupted-swap marker: %v", err)
	}

	// The cleanup after the commit does not depend on the request: a client
	// that has gone away by then still gets the previous audience reconciled.
	gone, hangUp := context.WithCancel(asUser(ctx, owner))
	hangUp()
	rec := post(gone, `{"to_email":"`+next+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner transfer = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		OwnerEmail    string `json:"owner_email"`
		PreviousOwner string `json:"previous_owner"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OwnerEmail != next || out.PreviousOwner != owner {
		t.Errorf("response = %s (err %v)", rec.Body.String(), err)
	}
	if c, _ := st.Get(ctx, next, conv.ID); c == nil || c.Multiplayer || c.TeamVisible {
		t.Errorf("the chat is not the new owner's private chat: %+v", c)
	}
	if _, err := os.Stat(filepath.Dir(skills)); !os.IsNotExist(err) {
		t.Errorf("the previous owner's skills are still in the workspace (err %v)", err)
	}
	// The submission admitted before the transfer cannot start a turn now,
	// and a new one from the previous owner is turned away.
	_, stopLate := context.WithCancel(ctx)
	defer stopLate()
	if _, _, _, ok, swept := srv.registerTurnGated(conv.ID, stopLate, admitted, nil, ""); ok || !swept {
		t.Errorf("a turn admitted before the transfer registered after it (ok=%v swept=%v)", ok, swept)
	}
	lateStatus := 0
	late := &steerMailbox{store: st, user: owner, convID: conv.ID}
	if srv.revalidateMultiplayerTurnAccess(ctx, owner, stale, late, nil, nil, func(code int, _ error) { lateStatus = code }) || lateStatus != http.StatusNotFound {
		t.Errorf("the previous owner's later submission was admitted (status %d), want a 404", lateStatus)
	}
	// The new owner's own submission is admitted and registers.
	fresh, _ := st.Get(ctx, next, conv.ID)
	mine := &steerMailbox{store: st, user: next, convID: conv.ID}
	if !srv.revalidateMultiplayerTurnAccess(ctx, next, fresh, mine, nil, nil, func(int, error) {}) {
		t.Error("the new owner's submission was refused")
	}
	if _, err := os.Stat(interrupted); !os.IsNotExist(err) {
		t.Errorf("the interrupted participant swap was not recovered before the transfer (err %v)", err)
	}
	// Their participant attachment is now in the workspace, where an
	// owner's attachments live.
	if _, err := os.Stat(filepath.Join(tools.WorkspaceDirForConversation(conv.ID), uploadsDir, "brief.csv")); err != nil {
		t.Errorf("the new owner's participant attachment was not moved into the workspace: %v", err)
	}
	// The previous owner no longer owns it, so asking again is a 404.
	if rec := post(asUser(ctx, owner), `{"to_email":"`+mate+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("previous owner's second transfer = %d, want 404", rec.Code)
	}
	// An admin may move any chat.
	if rec := post(asUserRole(ctx, "boss@elcanotek.com", store.RoleAdmin), `{"to_email":"`+mate+`"}`); rec.Code != http.StatusOK {
		t.Errorf("admin transfer = %d: %s", rec.Code, rec.Body.String())
	}
	if c, _ := st.Get(ctx, mate, conv.ID); c == nil {
		t.Error("the admin's transfer did not move the chat")
	}
}

// assertTransferNeedsAnIdleChat: a chat changes hands only when no turn is
// running in it and nothing holds its workspace, and while it does, no turn
// can register for it.
func assertTransferNeedsAnIdleChat(ctx context.Context, t *testing.T, srv *Server, st *scheduleFakeStore, convID, owner, next, mate string, post func(context.Context, string) *httptest.ResponseRecorder) {
	t.Helper()
	// While a turn is running the chat cannot change hands: the turn has the
	// workspace's private subtrees mid-swap.
	_, stopTurn := context.WithCancel(ctx)
	srv.inflightMu.Lock()
	srv.inflight[convID] = inflightEntry{buf: newTurnBuffer("t-running", ""), cancel: stopTurn}
	srv.inflightMu.Unlock()
	if rec := post(asUser(ctx, owner), `{"to_email":"`+next+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("transfer during a running turn = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if c, _ := st.Get(ctx, owner, convID); c == nil {
		t.Fatal("a transfer refused for a running turn moved the chat")
	}
	srv.inflightMu.Lock()
	delete(srv.inflight, convID)
	srv.inflightMu.Unlock()
	stopTurn()

	// Nor while the workspace is still held: by a turn that has ended but
	// not yet put the workspace back, or by an approval being executed.
	transferWorkspaceWait = 50 * time.Millisecond
	t.Cleanup(func() { transferWorkspaceWait = 10 * time.Second })
	releaseWorkspace := srv.workspaceLocks.lock(convID)
	if rec := post(asUser(ctx, owner), `{"to_email":"`+next+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("transfer while the workspace is held = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	releaseWorkspace()
	// And while a transfer is under way, no turn can register for the chat.
	endTransfer, idle := srv.beginTransfer(convID)
	if !idle {
		t.Fatal("an idle chat could not begin a transfer")
	}
	if _, again := srv.beginTransfer(convID); again {
		t.Error("a second transfer of the same chat began while the first was under way")
	}
	_, stopGated := context.WithCancel(ctx)
	if _, _, _, ok, swept := srv.registerTurnGated(convID, stopGated, &steerMailbox{store: st, user: mate, convID: convID}, nil, ""); ok || !swept {
		t.Errorf("a turn registered while the chat was changing hands (ok=%v swept=%v)", ok, swept)
	}
	stopGated()
	if !srv.transferInProgress(convID) {
		t.Error("a chat changing hands does not report a transfer in progress (decideApproval reads this)")
	}
	endTransfer()
	if srv.transferInProgress(convID) {
		t.Error("a finished transfer still reports as in progress")
	}

	// An approved action being executed is not idle either, and a refused
	// transfer leaves no mark behind.
	srv.executingApprovals.register(ctx, convID, owner, "ap-running")
	if _, idle := srv.beginTransfer(convID); idle {
		t.Error("a transfer began while an approved action was being executed")
	}
	if srv.transferInProgress(convID) {
		t.Error("a transfer refused for a running approval left the chat marked as changing hands")
	}
	srv.executingApprovals.unregister("ap-running")

	// The same goes for an approval being decided, whatever the decision;
	// and no decision is admitted while the chat is changing hands.
	endDecision, admitted := srv.beginApprovalDecision(convID)
	if !admitted {
		t.Fatal("an approval decision was not admitted on an idle chat")
	}
	if _, idle := srv.beginTransfer(convID); idle {
		t.Error("a transfer began while an approval was being decided")
	}
	endDecision()
	endTransfer, idle = srv.beginTransfer(convID)
	if !idle {
		t.Fatal("a transfer could not begin once the decision had finished")
	}
	if d := srv.decideApproval(ctx, ctx.Done(), owner, convID, "ap-any", approvalRequest{}); d.status != http.StatusConflict {
		t.Errorf("an approval decision during a transfer = %d, want 409", d.status)
	}
	endTransfer()
}

// TestTransferGatesLateStarters: a webhook turn for a chat that changed owner
// after the webhook created it does not start, and a model-suggestion card's
// decision keeps its admission until the caller has resolved it.
func TestTransferGatesLateStarters(t *testing.T) {
	t.Parallel()
	srv := &Server{inflight: make(map[string]inflightEntry)}
	_, stop := context.WithCancel(t.Context())
	defer stop()
	if _, _, _, ok := srv.registerTurn("fresh", stop); !ok {
		t.Fatal("a turn with no admission record could not register on a chat that never changed owner")
	}
	srv.inflightMu.Lock()
	srv.ownershipEpochs = map[string]uint64{"moved": 1}
	srv.inflightMu.Unlock()
	if _, _, _, ok := srv.registerTurn("moved", stop); ok {
		t.Error("a turn with no admission record registered on a chat that changed owner after it was created")
	}

	end, admitted := srv.beginApprovalDecision("c1")
	if !admitted {
		t.Fatal("decision not admitted")
	}
	d := approvalDecision{suggest: &store.Approval{}, release: end}
	if _, idle := srv.beginTransfer("c1"); idle {
		t.Error("a transfer began while a suggestion card was still being resolved")
	}
	d.release()
	if endTransfer, idle := srv.beginTransfer("c1"); !idle {
		t.Error("a transfer could not begin once the suggestion was resolved")
	} else {
		endTransfer()
	}
}

// TestMoveAcrossVolumes covers the copy path promoteParticipantAttachments
// falls back to when the stash and the workspace are on different volumes,
// for a file and for a directory.
func TestMoveAcrossVolumes(t *testing.T) {
	t.Parallel()
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "dir", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"a.csv": "a", filepath.Join("dir", "sub", "b.txt"): "b"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srcRoot, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()
	// copyEntryBetween is the cross-volume half: a plain file and a tree.
	if err := copyEntryBetween(context.Background(), srcRoot, "a.csv", dstRoot, "copied.csv"); err != nil {
		t.Fatalf("copy a file: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "copied.csv")); string(got) != "a" {
		t.Errorf("copied file = %q, want a", got)
	}
	if err := copyEntryBetween(context.Background(), srcRoot, "dir", dstRoot, "copied-dir"); err != nil {
		t.Fatalf("copy a tree: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "copied-dir", "sub", "b.txt")); string(got) != "b" {
		t.Errorf("copied tree file = %q, want b", got)
	}
	for _, name := range []string{"a.csv", "dir"} {
		if err := moveAcrossVolumes(context.Background(), srcRoot, name, dstRoot, name); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(src, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the source after the move", name)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "dir", "sub", "b.txt")); string(got) != "b" {
		t.Errorf("moved tree file = %q, want b", got)
	}
}

// TestMoveAcrossVolumesCopyFallback runs the copy moveAcrossVolumes falls back
// to when the rename fails (across filesystems): a file and a tree arrive
// with their modes, as a rename would have kept them, a read-only directory
// arrives read-only and leaves the source whole, a symbolic link — on its own
// or inside the tree, dangling or not — arrives as a link with the same
// target, a FIFO is refused and stays in the source, nothing the copy wrote
// is left behind, and names beside the destination are left as they were,
// <name>.transfer-tmp (an earlier version's name for a copy) included.
func TestMoveAcrossVolumesCopyFallback(t *testing.T) {
	moveRename = func(*os.Root, string, *os.Root, string) error { return syscall.EXDEV }
	t.Cleanup(func() { moveRename = renameBetween })
	src, dst := t.TempDir(), t.TempDir()
	t.Cleanup(func() { chmodTreeWritable(src, dst) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(src, "dir", "sub"), 0o750))
	must(os.MkdirAll(filepath.Join(src, "ro"), 0o750))
	for name, body := range map[string]string{"a.csv": "a", filepath.Join("dir", "sub", "b.txt"): "b", filepath.Join("ro", "r.txt"): "r"} {
		must(os.WriteFile(filepath.Join(src, name), []byte(body), 0o640))
	}
	must(os.Chmod(filepath.Join(src, "ro"), 0o500))
	links := map[string]string{
		"link":                            "a.csv",
		"far":                             "/nonexistent-fleet-test/far",
		filepath.Join("dir", "sub", "up"): "../../a.csv",
	}
	for name, target := range links {
		must(os.Symlink(target, filepath.Join(src, name)))
	}
	must(syscall.Mkfifo(filepath.Join(src, "pipe"), 0o600))
	// Names a person gave, which earlier versions used for a copy in progress.
	must(os.MkdirAll(filepath.Join(dst, "dir.transfer-tmp"), 0o755))
	must(os.WriteFile(filepath.Join(dst, "dir.transfer-tmp", "junk"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(dst, "a.csv.transfer-tmp"), []byte("junk"), 0o644))
	srcRoot, err := os.OpenRoot(src)
	must(err)
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dst)
	must(err)
	defer dstRoot.Close()

	for _, name := range []string{"a.csv", "dir", "ro"} {
		if err := moveAcrossVolumes(context.Background(), srcRoot, name, dstRoot, name); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(src, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the source after the move", name)
		}
	}
	for rel, want := range map[string]struct {
		mode fs.FileMode
		body string
	}{
		"a.csv":                              {0o640, "a"},
		"dir":                                {fs.ModeDir | 0o750, ""},
		filepath.Join("dir", "sub"):          {fs.ModeDir | 0o750, ""},
		filepath.Join("dir", "sub", "b.txt"): {0o640, "b"},
		"ro":                                 {fs.ModeDir | 0o500, ""},
		filepath.Join("ro", "r.txt"):         {0o640, "r"},
	} {
		info, err := os.Lstat(filepath.Join(dst, rel))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if info.Mode() != want.mode {
			t.Errorf("%s mode = %v, want %v", rel, info.Mode(), want.mode)
		}
		if want.body != "" {
			if b, _ := os.ReadFile(filepath.Join(dst, rel)); string(b) != want.body {
				t.Errorf("%s = %q, want %q", rel, b, want.body)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, "dir", "junk")); !os.IsNotExist(err) {
		t.Error("dir.transfer-tmp's content ended up in the moved tree")
	}
	for _, name := range []string{"link", "far"} {
		if err := moveAcrossVolumes(context.Background(), srcRoot, name, dstRoot, name); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(src, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still in the source after the move", name)
		}
	}
	for name, want := range links {
		got, err := os.Readlink(filepath.Join(dst, name))
		if err != nil || got != want {
			t.Errorf("%s arrived as %q (%v), want a link to %q", name, got, err, want)
		}
	}
	if err := moveAcrossVolumes(context.Background(), srcRoot, "pipe", dstRoot, "pipe"); err == nil {
		t.Error("a FIFO was moved")
	}
	if _, err := os.Lstat(filepath.Join(src, "pipe")); err != nil {
		t.Errorf("the refused FIFO left the source: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "pipe")); !os.IsNotExist(err) {
		t.Errorf("the refused FIFO arrived anyway: %v", err)
	}
	for _, dir := range []string{src, dst} {
		if left := moveLeftovers(t, dir); len(left) > 0 {
			t.Errorf("left behind in %s: %v", dir, left)
		}
	}
	// Names that earlier versions gave a copy in progress are a person's
	// names now: the move leaves them as they were.
	if b, err := os.ReadFile(filepath.Join(dst, "a.csv.transfer-tmp")); err != nil || string(b) != "junk" {
		t.Errorf("a.csv.transfer-tmp = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "dir.transfer-tmp", "junk")); err != nil || string(b) != "x" {
		t.Errorf("dir.transfer-tmp/junk = %q, %v", b, err)
	}
}

// The copy's new names are created exclusively: a symbolic link already at
// the destination name — a file's or a directory's — is refused, never
// written through.
func TestCopyEntryBetweenRefusesAnExistingDestination(t *testing.T) {
	t.Parallel()
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "dir", "f.txt"), []byte("f"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.csv"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dst, "elsewhere"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "kept.csv"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dst, "dir.tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("kept.csv", filepath.Join(dst, "a.tmp")); err != nil {
		t.Fatal(err)
	}
	srcRoot, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()
	if err := copyEntryBetween(context.Background(), srcRoot, "dir", dstRoot, "dir.tmp"); err == nil {
		t.Error("a tree was copied onto a symbolic link")
	}
	if err := copyEntryBetween(context.Background(), srcRoot, "a.csv", dstRoot, "a.tmp"); err == nil {
		t.Error("a file was copied onto a symbolic link")
	}
	if _, err := os.Stat(filepath.Join(dst, "elsewhere", "f.txt")); !os.IsNotExist(err) {
		t.Errorf("the tree was written through the link: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "kept.csv")); string(b) != "kept" {
		t.Errorf("the file was written through the link: %q", b)
	}
}

// TestTransferCancelsAnInputTheQueueHasPickedUp: Carol takes part in Alice's
// Multiplayer chat and has a message waiting behind a turn that has just
// ended. The drain claims it ('running' under a claim placeholder, with no
// turn registered yet) and Alice transfers the chat to Carol in that window,
// before the launch has loaded the chat or while it prepares the turn. No
// turn is running, so the transfer goes through; the message Carol queued as
// a participant must not then start on her connectors, as the owner's, after
// a transfer that promised nothing would run until she starts it. It is
// cancelled and no turn runs.
func TestTransferCancelsAnInputTheQueueHasPickedUp(t *testing.T) {
	const alice, carol = "alice@x.com", "carol@x.com"
	for _, when := range []string{"before the launch loads the chat", "while the launch prepares the turn"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
			s := serverFixture(t)
			seedUsers(t, s, alice, carol)
			ctx := t.Context()
			conv, err := s.store.CreateConversation(ctx, alice, "Deals", "victoria", "openrouter/auto", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.SetConversationMultiplayer(ctx, alice, conv.ID, true, []string{carol}, nil); err != nil {
				t.Fatal(err)
			}
			eng := &gatedEngine{started: make(chan struct{}, 4), release: make(chan struct{}, 4)}
			s.agent = eng
			t.Cleanup(func() { eng.release <- struct{}{} })
			if _, _, err := s.store.EnqueueInput(ctx, store.InputQueueRow{
				ID: "q-carol", ConversationID: conv.ID, UserEmail: carol, ClientInputID: "cli-q-carol",
				Message: "carol's next", Attachments: "[]", Mode: store.InputModeQueued,
			}); err != nil {
				t.Fatal(err)
			}
			transfer := func() {
				t.Helper()
				w := do(t, s.Routes(), http.MethodPost, "/conversations/"+conv.ID+"/transfer", map[string]any{"to_email": carol}, alice)
				if w.Code != http.StatusOK {
					t.Fatalf("transfer with no turn running = %d: %s", w.Code, w.Body.String())
				}
			}

			var launched bool
			if when == "before the launch loads the chat" {
				row, err := s.store.ClaimNextQueuedInput(ctx, conv.ID, store.ClaimTurnPrefix+"drain")
				if err != nil || row == nil {
					t.Fatalf("claim: row=%v err=%v", row, err)
				}
				transfer()
				launched = s.launchQueuedTurn(conv.ID, row)
			} else {
				pause, done := launchPausedInPrep(t, s, conv.ID)
				transfer()
				close(pause.proceed)
				select {
				case launched = <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("launchQueuedTurn did not return")
				}
			}
			if !launched {
				t.Fatal("launchQueuedTurn reported a lost registerTurn race; no turn was running")
			}
			time.Sleep(150 * time.Millisecond)
			if n := eng.turns.Load(); n != 0 {
				t.Fatalf("the input claimed before the transfer started %d turn(s) after it", n)
			}
			if got, err := s.store.LookupInput(ctx, conv.ID, "cli-q-carol"); err != nil || got == nil || got.State != store.InputStateCancelled {
				t.Fatalf("claimed input after the transfer = %+v (err %v), want cancelled", got, err)
			}
		})
	}
}
