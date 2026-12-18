package httpapi

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ElcanoTek/fleet/internal/accountdelete"
	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/rmtree/rmtreetest"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// The sandbox writes a chat's workspace as the files' owner and can make a
// directory in it read-only or unsearchable; a participant's attachments/
// keeps those modes in the private stash, and the trees below are removed
// with them. Each test fills a tree with rmtreetest.ReadOnlyTree and expects it
// gone, with nothing a link in it led to touched.

// sandboxDir makes dir and fills it with rmtreetest.ReadOnlyTree.
func sandboxDir(t *testing.T, dir string) func(testing.TB) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return rmtreetest.ReadOnlyTree(t, dir)
}

// assertNoFilesLeft fails t if anything but a directory is left under dir, or
// a tree set aside or held by an account deletion.
func assertNoFilesLeft(t *testing.T, dir string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			t.Errorf("%s cannot be read: %v", path, err)
		case accountdelete.IsAside(d.Name()) || accountdelete.IsHeld(d.Name()):
			t.Errorf("%s is left aside or held", path)
		case !d.IsDir():
			t.Errorf("%s is left on disk", path)
		}
		return nil
	})
}

// Deleting an account from Settings → Admin → Users whose private workspace
// trees in other people's chats hold directories the sandbox made read-only
// leaves nothing of the account on disk, and answers 204: nothing was left.
func TestAdminDeleteRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	s := memberFixture(t, "boss@x.com", "u@x.com")
	setRole(t, s, "boss@x.com", "admin", "")
	att := t.TempDir()
	s.cfg.EmailAttachmentDir = att
	digest := accountdelete.Digest("u@x.com")
	checks := []func(testing.TB){
		sandboxDir(t, filepath.Join(accountdelete.PrivateWorkspaceRoot(att), "conv-1", "participants", digest, uploadsDir, "unpacked")),
		sandboxDir(t, filepath.Join(accountdelete.PrivateWorkspaceRoot(att), "conv-2", "participants", digest, uploadsDir)),
		sandboxDir(t, filepath.Join(accountdelete.UploadsDir(att, "u@x.com"), "tok")),
	}
	if w := do(t, s.Routes(), http.MethodDelete, "/admin/users/u@x.com", nil, "boss@x.com"); w.Code != http.StatusNoContent {
		t.Fatalf("status %d body %s, want 204", w.Code, w.Body.String())
	}
	for _, check := range checks {
		check(t)
	}
	assertNoFilesLeft(t, att)
}

// The maintenance pass removes the trees of an address with no account —
// orphans, and trees a deletion left set aside — whatever modes the sandbox
// gave the directories in them.
func TestMaintenanceRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	s := memberFixture(t, "live@x.com")
	att := t.TempDir()
	s.cfg.EmailAttachmentDir = att
	digest := accountdelete.Digest("gone@x.com")
	checks := make([]func(testing.TB), 0, 4)
	checks = append(checks,
		sandboxDir(t, filepath.Join(accountdelete.PrivateWorkspaceRoot(att), "conv-1", "participants", digest, uploadsDir)),
		sandboxDir(t, filepath.Join(accountdelete.UploadsDir(att, "gone@x.com"), "tok")))
	// Trees a deletion set aside and never removed: the deletion stopped
	// long ago.
	for _, tree := range []string{
		filepath.Join(accountdelete.PrivateWorkspaceRoot(att), "conv-2", "participants", digest),
		accountdelete.UploadsDir(att, "gone-earlier@x.com"),
	} {
		if err := os.MkdirAll(tree, 0o700); err != nil {
			t.Fatal(err)
		}
		aside, moved, err := accountdelete.SetAside(tree, filepath.Base(tree))
		if err != nil || !moved {
			t.Fatalf("SetAside(%s) = %v, %v", tree, moved, err)
		}
		checks = append(checks, sandboxDir(t, filepath.Join(aside.To, "unpacked")))
		setAsideLongAgo(t, aside.To)
	}
	s.sweepDeletedAccounts(context.Background())
	for _, check := range checks {
		check(t)
	}
	assertNoFilesLeft(t, att)
}

// Deleting a conversation removes its private stash, with whatever modes the
// sandbox gave the participants' attachments in it.
func TestConversationStashRemovalRemovesWhatTheSandboxMadeReadOnly(t *testing.T) {
	t.Parallel()
	att := t.TempDir()
	s := &Server{cfg: &config.Config{EmailAttachmentDir: att}}
	stash, err := s.privateWorkspaceStashDir("conv-gone")
	if err != nil {
		t.Fatal(err)
	}
	check := sandboxDir(t, filepath.Join(stash, "participants", accountdelete.Digest("p@x.com"), uploadsDir))
	s.removeConversationPrivateStash("conv-gone")
	check(t)
	if _, err := os.Lstat(stash); !os.IsNotExist(err) {
		t.Errorf("the conversation's stash survived (Lstat err %v)", err)
	}
}

// A skill the user disabled or deleted leaves the conversation workspace on
// the next turn, also when the sandbox made its directory read-only. Not
// parallel: it sets the workspace root.
func TestMaterializeUserSkillsRemovesAStaleSkillTheSandboxMadeReadOnly(t *testing.T) {
	t.Setenv("FLEET_WORKSPACE_ROOT", t.TempDir())
	st := &skillsFakeStore{fakeChatStore: newFakeChatStore(), skills: []store.UserSkill{
		{ID: "1", Name: "deal-check", Description: "verify a deal sheet before it goes out", Body: "Check the totals.", Status: store.UserSkillStatusActive},
	}}
	s := &Server{store: st}
	if entries := s.materializeUserSkills(context.Background(), "u@x.com", "conv-skills-ro"); len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	wsDir, _ := tools.EnsureWorkspaceDir("conv-skills-ro")
	check := rmtreetest.ReadOnlyTree(t, filepath.Join(wsDir, userSkillsRoot, "deal-check"))
	st.skills = nil // deleted
	if entries := s.materializeUserSkills(context.Background(), "u@x.com", "conv-skills-ro"); len(entries) != 0 {
		t.Fatalf("a deleted skill is still in the roster: %+v", entries)
	}
	check(t)
}

// sweepRecorder records the roots store.SweepOrphanWorkspaces is asked to
// sweep.
type sweepRecorder struct {
	*fakeChatStore
	roots []string
}

func (r *sweepRecorder) SweepOrphanWorkspaces(_ context.Context, root string) (int, error) {
	r.roots = append(r.roots, root)
	return 0, nil
}

// With no attachment directory, the private stash is the one beside the
// workspace root, which the sweep of that root also sweeps: right after it,
// the stash sweep does not sweep it again, so a tree that cannot be removed
// is tried, and logged, once per pass. Elsewhere, or with no workspace sweep
// before it, the stash is swept. Not parallel: it sets the workspace root.
func TestStashBesideTheWorkspacesIsSweptOncePerPass(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "workspaces")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_WORKSPACE_ROOT", ws)
	beside := filepath.Join(base, ".fleet-private-workspaces")
	att := t.TempDir()
	for _, tc := range []struct {
		name                string
		attachmentDir       string
		afterWorkspaceSweep bool
		want                []string
	}{
		{"beside the workspaces, after their sweep", "", true, nil},
		{"beside the workspaces, on its own", "", false, []string{beside}},
		{"in the attachment directory, after the workspace sweep", att, true, []string{accountdelete.PrivateWorkspaceRoot(att)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &sweepRecorder{fakeChatStore: newFakeChatStore()}
			s := &Server{cfg: &config.Config{EmailAttachmentDir: tc.attachmentDir}, store: rec}
			s.sweepOrphanPrivateWorkspaceStashes(context.Background(), tc.afterWorkspaceSweep)
			if !slices.Equal(rec.roots, tc.want) {
				t.Errorf("swept %q, want %q", rec.roots, tc.want)
			}
		})
	}
	// A workspace root that is not there was not swept, nor the stash
	// beside it: the stash sweep does it.
	if err := os.Remove(ws); err != nil {
		t.Fatal(err)
	}
	rec := &sweepRecorder{fakeChatStore: newFakeChatStore()}
	s := &Server{cfg: &config.Config{}, store: rec}
	s.sweepOrphanPrivateWorkspaceStashes(context.Background(), true)
	if !slices.Equal(rec.roots, []string{beside}) {
		t.Errorf("with no workspace root: swept %q, want %q", rec.roots, []string{beside})
	}
}
