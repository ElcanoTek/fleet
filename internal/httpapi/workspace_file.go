// Per-conversation workspace file fetch:
// GET /conversations/{id}/workspace/<path>. Split out of server.go (#1127).

package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/ElcanoTek/fleet/internal/accountdelete"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/rmtree"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
	"github.com/ElcanoTek/fleet/internal/tools"
)

// handleWorkspaceFile streams a single file from the per-conversation
// workspace dir so the chat UI can render images / files the agent
// produced via run_python or wrote with write_file. Used by the
// markdown img interceptor in chat-experience.tsx — when the agent
// writes `![chart](spend_chart.png)` and saves spend_chart.png to its
// workspace, the UI rewrites the relative src to
// `/api/conversations/<convID>/workspace/spend_chart.png` and the
// browser fetches it from this handler.
//
// Auth: same as every other conversation route — the caller must own
// the conversation. The conversation directory is opened without
// following a symbolic link (a link there gets the same 404 as a missing
// file), relPath is resolved inside it — .. traversal and absolute paths
// are rejected, and a symlink is followed only while it stays inside the
// directory — and the file is opened with no link followed at any
// component, so nothing outside the workspace can be served.
func (s *Server) handleWorkspaceFile(w http.ResponseWriter, r *http.Request, convID, relPath string) {
	user := userFromCtx(r.Context())
	conv, ok := s.conversationOr404(w, r, user, convID, true, "conversation not found")
	if !ok {
		return
	}

	if relPath == "" {
		http.Error(w, "file path required", http.StatusBadRequest)
		return
	}
	// relPath comes from r.URL.Path, which net/http has ALREADY
	// percent-decoded once (spaces, parens, unicode in pandas/matplotlib
	// filenames arrive as themselves). It must not be decoded a second time:
	// that turned a literal `%` in an agent-written filename into a "bad
	// path encoding" 400 (`100%.png`) or a lookup of the wrong name
	// (`rate%20final.csv` → `rate final.csv` → 404).

	// Resolve the requested file inside the conversation workspace with the
	// shared guard (tools.OpenConversationDir + WorkspaceDir.Resolve): a
	// conversation directory that is a symbolic link is refused, `..`,
	// absolute and NUL paths are rejected up front, and a symlink is followed
	// only while it stays inside the directory, so a `ln -s /etc/passwd p`
	// the agent wrote answers 400 rather than serving a host file.
	isOwner := pgtext.SameEmail(conv.UserEmail, user) || conv.UserEmail == ""
	swapUnlock := s.workspaceSwapLocks.lock(convID)
	swapUnlocked := false
	releaseSwap := func() {
		if !swapUnlocked {
			swapUnlocked = true
			swapUnlock()
		}
	}
	defer releaseSwap()
	// A chat that has changed owner in this process: the access check above
	// may have been made just before the transfer, and the transfer moves
	// private files around under this same lock (docs/CHAT-TRANSFER.md). So
	// the check is made again now that the lock is held, and what is served
	// is decided by who owns the chat now.
	if s.currentOwnershipEpoch(convID) > 0 {
		if conv, ok = s.conversationOr404(w, r, user, convID, true, "conversation not found"); !ok {
			return
		}
		isOwner = pgtext.SameEmail(conv.UserEmail, user) || conv.UserEmail == ""
	}
	rawWsDir := tools.WorkspaceDirForConversation(convID)
	baseRawDir := rawWsDir
	cleanRel := filepath.ToSlash(filepath.Clean(relPath))
	participantActive := s.isParticipantWorkspaceActive(convID, conv.UserEmail)
	callerIsActiveParticipant := !isOwner && s.isActiveParticipantUser(convID, user)
	if isPrivateWorkspacePath(cleanRel) {
		if isOwner {
			if participantActive {
				stashRoot, serr := s.privateWorkspaceStashDir(convID)
				if serr != nil {
					http.Error(w, "file not found", http.StatusNotFound)
					return
				}
				baseRawDir = filepath.Join(stashRoot, "owner")
			}
		} else if !callerIsActiveParticipant {
			if cleanRel != uploadsDir && !strings.HasPrefix(cleanRel, uploadsDir+"/") {
				http.Error(w, "file not found", http.StatusNotFound)
				return
			}
			stashRoot, serr := s.privateWorkspaceStashDir(convID)
			if serr != nil {
				http.Error(w, "file not found", http.StatusNotFound)
				return
			}
			baseRawDir = filepath.Join(stashRoot, "participants", participantDigest(user))
		}
	}
	// The conversation directory is opened without following a symbolic link
	// (the sandbox can rename it and leave one in its place), and every later
	// step goes through that open directory. A link there gets the same 404 as
	// a missing file. The private stash is host-only, so it opens as given.
	var wsDir *tools.WorkspaceDir
	var err error
	if baseRawDir == rawWsDir {
		wsDir, err = tools.OpenConversationDir(r.Context(), convID)
	} else {
		wsDir, err = tools.OpenHostDir(baseRawDir)
	}
	if err != nil {
		switch {
		case errors.Is(err, tools.ErrWorkspaceDirLink):
			// Logged once, rate-limited, by the opener.
			http.Error(w, "file not found", http.StatusNotFound)
		case baseRawDir != rawWsDir:
			http.Error(w, "file not found", http.StatusNotFound)
		default:
			http.Error(w, "workspace unavailable", http.StatusNotFound)
		}
		return
	}
	defer wsDir.Close()
	// Resolve the request inside the opened directory: `..`/absolute/NUL paths
	// are rejected up front, links are followed only while they stay inside it
	// (so a `ln -s /etc/passwd p` the agent wrote is refused), and the result is
	// the canonical name the owner-private check below judges.
	rel, err := wsDir.Resolve(relPath)
	switch {
	case errors.Is(err, tools.ErrUnsafePath):
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	case errors.Is(err, tools.ErrPathEscapesWorkspace):
		http.Error(w, "path escapes workspace", http.StatusBadRequest)
		return
	case os.IsNotExist(err):
		http.Error(w, "file not found", http.StatusNotFound)
		return
	case err != nil:
		writeInternalError(w, r, err)
		return
	}
	// What a private workspace move has in transit can be anyone's private
	// files, and is no workspace file: it is served to no one, whether asked
	// for by its own name or through a link to it, from the conversation
	// directory or the stash (isMoveLeftoverPath).
	if isMoveLeftoverPath(filepath.ToSlash(rel)) {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	if baseRawDir == rawWsDir && isPrivateWorkspacePath(filepath.ToSlash(rel)) {
		allowedInWs := (isOwner && !participantActive) || callerIsActiveParticipant
		if !allowedInWs {
			http.Error(w, "file not found", http.StatusNotFound)
			return
		}
	}
	// The canonical name has no link in it; open it refusing a link at any
	// component, so nothing the sandbox swaps in after the resolution is
	// followed (and a FIFO cannot hang the request). The type is judged on
	// the opened descriptor.
	if rel == "." {
		releaseSwap()
		http.Error(w, "path is not a regular file", http.StatusBadRequest)
		return
	}
	f, info, err := tools.OpenNoFollow(wsDir.Root, rel)
	releaseSwap()
	switch {
	case errors.Is(err, tools.ErrNotRegularFile):
		http.Error(w, "path is not a regular file", http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, "file unavailable", http.StatusNotFound)
		return
	}
	defer f.Close()
	resolvedAbs := filepath.Join(wsDir.Path(), rel)

	// Content-Type from extension; mime.TypeByExtension handles the
	// common suffixes (.png/.jpg/.jpeg/.svg/.pdf/.csv/.json/.txt) and
	// returns "" for unknown — http.ServeContent's sniffing then takes
	// over. Either way the browser gets something it can render or
	// download.
	ctype := mime.TypeByExtension(filepath.Ext(resolvedAbs))
	if ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}
	// Agents can overwrite a filename on later turns. Keep private browser
	// caching, but revalidate before reuse so a corrected chart or download
	// cannot remain stale for a day at the same URL.
	w.Header().Set("Cache-Control", "private, no-cache")

	http.ServeContent(w, r, filepath.Base(resolvedAbs), info.ModTime(), f)
}

// errWorkspaceUnavailable is the fixed text a browser gets when the
// conversation workspace cannot be prepared; the detail, which can name host
// paths, goes to the log.
var errWorkspaceUnavailable = errors.New("workspace unavailable")

// participantDigest names a participant's private workspace tree: the one
// digest account deletion and its maintenance sweep remove by
// (accountdelete.Digest).
func participantDigest(userEmail string) string {
	return accountdelete.Digest(userEmail)
}

func (s *Server) privateWorkspaceStashRoot() (string, error) {
	if s.cfg != nil {
		if base := strings.TrimSpace(s.cfg.EmailAttachmentDir); base != "" {
			abs, err := filepath.Abs(base)
			if err != nil {
				return "", err
			}
			return filepath.Join(filepath.Clean(abs), store.AttachmentPrivateStashDir), nil
		}
	}
	_, stash, err := workspaceSiblingStash()
	return stash, err
}

// workspaceSiblingStash returns the conversation workspace root and the
// private stash beside it, .fleet-private-<base>: the stash when no
// attachment directory is set, and the one store.SweepOrphanWorkspaces
// sweeps along with the workspace root.
func workspaceSiblingStash() (wsRoot, stash string, err error) {
	wsRoot, err = filepath.Abs(tools.WorkspaceDirForConversation(""))
	if err != nil {
		return "", "", err
	}
	wsRoot = filepath.Clean(wsRoot)
	return wsRoot, filepath.Join(filepath.Dir(wsRoot), ".fleet-private-"+filepath.Base(wsRoot)), nil
}

// privateWorkspaceStashDir returns the host-only control-plane directory used
// to isolate per-sender private workspace trees (attachments/ and user-skills/)
// outside the conversation workspace mounted into sandboxes.
func (s *Server) privateWorkspaceStashDir(convID string) (string, error) {
	if convID == "" || !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
		return "", errors.New("invalid conversation id")
	}
	root, err := s.privateWorkspaceStashRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, convID), nil
}

// openPrivateStashBase opens the directory that holds every conversation's
// private stash (privateWorkspaceStashRoot) as an os.Root, creating it first
// when create is set. Without create, a base that does not exist yet opens as
// nil: no conversation has stashed anything.
func (s *Server) openPrivateStashBase(create bool) (*os.Root, error) {
	base, err := s.privateWorkspaceStashRoot()
	if err != nil {
		return nil, err
	}
	if create {
		// The one stash directory made by path: the base is server
		// configuration (EMAIL_ATTACHMENT_DIR, else beside the workspace root)
		// and names no conversation or participant. Everything under it is
		// made through the opened root.
		if err := os.MkdirAll(base, 0o750); err != nil { //nolint:gosec,nolintlint // G703: base comes from server configuration, never from request input. gosec's taint analysis reaches it through the *Server value on some call-graph orders and not others, so the directive is exempt from the unused check.
			return nil, err
		}
	}
	root, err := os.OpenRoot(base)
	if !create && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return root, err
}

// openConversationStash opens convID's private stash directory
// (privateWorkspaceStashDir) as an os.Root. Every step of a participant
// workspace swap works inside it by fixed names and a participant's digest,
// so none of them can reach outside it. With create the directory is made
// first when missing; without, a stash that does not exist opens as nil:
// nothing was ever stashed for the conversation, and there is nothing to
// recover or restore from it.
func (s *Server) openConversationStash(convID string, create bool) (*os.Root, error) {
	if convID == "" || !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
		return nil, errors.New("invalid conversation id")
	}
	base, err := s.openPrivateStashBase(create)
	if err != nil || base == nil {
		return nil, err
	}
	defer base.Close()
	if create {
		if err := base.MkdirAll(convID, 0o750); err != nil {
			return nil, err
		}
	}
	stash, err := base.OpenRoot(convID)
	if !create && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return stash, err
}

// removeConversationPrivateStash removes a deleted conversation's private
// stash: its participants' attachments, and the owner's while a participant's
// turn was swapped in. One it cannot remove is logged, and the maintenance
// pass tries again (sweepOrphanPrivateWorkspaceStashes).
func (s *Server) removeConversationPrivateStash(convID string) {
	if convID == "" || !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
		return
	}
	base, err := s.openPrivateStashBase(false)
	if err != nil || base == nil {
		return
	}
	defer base.Close()
	if err := removePrivateTree(base, convID); err != nil {
		logging.From(context.Background()).Warn("conversations: removing a deleted conversation's private workspace stash failed; the maintenance pass tries again",
			"err", safe.LogSafe(err.Error()))
	}
}

// purgeParticipantPrivateStashes removes userEmail's participant trees from
// every conversation's private workspace stash, each under the conversation's
// swap lock and through accountdelete.RemoveOrphanTree (live), and returns the
// first failure (the remaining trees are still tried). A tree left behind by a
// failure is reported by the caller (accountdelete.PrivateWorkspacesFailed)
// and removed by the maintenance pass once its digest is no account's
// (removeOrphanParticipantStashes).
func (s *Server) purgeParticipantPrivateStashes(userEmail string, live func(digest string) (bool, error)) error {
	userEmail = pgtext.EmailKey(userEmail)
	if userEmail == "" {
		return nil
	}
	digest := participantDigest(userEmail)
	// A participant turn running under the address is the deleted account's
	// unless a new account holds the address by now.
	again, lerr := live(digest)
	theirs := lerr != nil || !again
	if theirs {
		s.inflightMu.Lock()
		for convID, activeUser := range s.activeParticipantWorkspaces {
			if pgtext.SameEmail(activeUser, userEmail) {
				if s.purgedParticipantWorkspaces == nil {
					s.purgedParticipantWorkspaces = make(map[string]bool)
				}
				s.purgedParticipantWorkspaces[convID+"\x00"+userEmail] = true
			}
		}
		s.inflightMu.Unlock()
	}
	root, err := s.privateWorkspaceStashRoot()
	if err != nil {
		return err
	}
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var firstErr error
	for _, d := range entries {
		if !d.IsDir() {
			continue
		}
		convID := d.Name()
		if !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
			continue
		}
		path := filepath.Join(root, convID, "participants", digest)
		unlock := s.workspaceSwapLocks.lock(convID)
		if theirs && s.isActiveParticipantUser(convID, userEmail) {
			s.markParticipantWorkspacePurged(convID, userEmail)
		}
		// RemoveIfNoAccount asks live again right before the removal: a tree
		// whose address holds a new account by then is left to it, and
		// reported (accountdelete.ErrHeldByNewAccount); any other error
		// leaves the tree and is reported.
		if err := accountdelete.RemoveIfNoAccount(path, digest, live); err != nil && firstErr == nil {
			firstErr = err
		}
		unlock()
	}
	return firstErr
}

// setAsideParticipantStashes moves userEmail's participant trees aside in
// every conversation's private workspace stash (accountdelete.SetAside), each
// under the conversation's swap lock, for an account deletion that has not
// committed yet: the account still holds the address. Every participant turn
// of the account still running is marked so it does not move its tree back
// as it ends — whether or not a stash tree was there to move (a running
// turn's files are in the conversation's workspace). It returns what it
// moved, the undo that clears every mark it set (called when the deletion
// does not commit), and the first failure.
func (s *Server) setAsideParticipantStashes(userEmail string) ([]accountdelete.AsideTree, func(), error) {
	userEmail = pgtext.EmailKey(userEmail)
	if userEmail == "" {
		return nil, nil, nil
	}
	var marked []string
	s.inflightMu.Lock()
	for convID, activeUser := range s.activeParticipantWorkspaces {
		if pgtext.SameEmail(activeUser, userEmail) {
			marked = append(marked, convID)
		}
	}
	s.inflightMu.Unlock()
	for _, convID := range marked {
		unlock := s.workspaceSwapLocks.lock(convID)
		s.markParticipantWorkspacePurged(convID, userEmail)
		unlock()
	}
	undo := func() {
		for _, convID := range marked {
			unlock := s.workspaceSwapLocks.lock(convID)
			s.takeParticipantWorkspacePurged(convID, userEmail)
			unlock()
		}
	}
	root, err := s.privateWorkspaceStashRoot()
	if err != nil || root == "" {
		return nil, undo, err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, undo, nil
	}
	if err != nil {
		return nil, undo, err
	}
	digest := participantDigest(userEmail)
	var aside []accountdelete.AsideTree
	var firstErr error
	for _, d := range entries {
		convID := d.Name()
		if !d.IsDir() || !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
			continue
		}
		unlock := s.workspaceSwapLocks.lock(convID)
		t, moved, err := accountdelete.SetAside(filepath.Join(root, convID, "participants", digest), digest)
		unlock()
		if err != nil {
			firstErr = firstErrOf(firstErr, err)
			continue
		}
		if moved {
			aside = append(aside, t)
		}
	}
	return aside, undo, firstErr
}

// firstErrOf is a when it is set, else b.
func firstErrOf(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func (s *Server) markParticipantWorkspacePurged(convID, userEmail string) {
	userKey := pgtext.EmailKey(userEmail)
	if convID == "" || userKey == "" {
		return
	}
	s.inflightMu.Lock()
	if s.purgedParticipantWorkspaces == nil {
		s.purgedParticipantWorkspaces = make(map[string]bool)
	}
	s.purgedParticipantWorkspaces[convID+"\x00"+userKey] = true
	s.inflightMu.Unlock()
}

func (s *Server) takeParticipantWorkspacePurged(convID, userEmail string) bool {
	userKey := pgtext.EmailKey(userEmail)
	if convID == "" || userKey == "" {
		return false
	}
	k := convID + "\x00" + userKey
	s.inflightMu.Lock()
	purged := s.purgedParticipantWorkspaces[k]
	delete(s.purgedParticipantWorkspaces, k)
	s.inflightMu.Unlock()
	return purged
}

func (s *Server) isActiveParticipantUser(convID, userEmail string) bool {
	if convID == "" || strings.TrimSpace(userEmail) == "" {
		return false
	}
	s.inflightMu.Lock()
	active := s.activeParticipantWorkspaces[convID]
	s.inflightMu.Unlock()
	return active != "" && pgtext.SameEmail(active, userEmail)
}

func (s *Server) setParticipantWorkspaceActive(convID, user string, unlock func()) {
	s.inflightMu.Lock()
	if user != "" {
		if s.activeParticipantWorkspaces == nil {
			s.activeParticipantWorkspaces = make(map[string]string)
		}
		s.activeParticipantWorkspaces[convID] = user
	}
	if unlock != nil {
		if s.activeWorkspaceUnlocks == nil {
			s.activeWorkspaceUnlocks = make(map[string]func())
		}
		s.activeWorkspaceUnlocks[convID] = unlock
	}
	s.inflightMu.Unlock()
}

func (s *Server) clearParticipantWorkspaceActive(convID string) {
	s.inflightMu.Lock()
	delete(s.activeParticipantWorkspaces, convID)
	unlock := s.activeWorkspaceUnlocks[convID]
	delete(s.activeWorkspaceUnlocks, convID)
	s.inflightMu.Unlock()
	if unlock != nil {
		unlock()
	}
}

func (s *Server) isParticipantWorkspaceActiveInMemory(convID, ownerEmail string) bool {
	s.inflightMu.Lock()
	user := s.activeParticipantWorkspaces[convID]
	s.inflightMu.Unlock()
	if user != "" && (ownerEmail == "" || !pgtext.SameEmail(user, ownerEmail)) {
		return true
	}
	if entry, ok := s.getInflight(convID); ok && entry.IsRunning() && entry.steer != nil && entry.steer.user != "" && !pgtext.SameEmail(entry.steer.user, ownerEmail) {
		return true
	}
	return false
}

// sweepOrphanPrivateWorkspaceStashes removes the private stash of every
// deleted conversation and finishes the swaps an interrupted process left.
// afterWorkspaceSweep says the caller has just swept the workspace root
// (store.SweepOrphanWorkspaces): a sweep of an existing workspace root also
// sweeps the stash beside it (workspaceSiblingStash), so when that is the
// stash, it is not swept again, and a tree that cannot be removed is tried,
// and logged, once per pass.
func (s *Server) sweepOrphanPrivateWorkspaceStashes(ctx context.Context, afterWorkspaceSweep bool) {
	root, err := s.privateWorkspaceStashRoot()
	if err != nil || root == "" {
		return
	}
	sweptAlready := false
	if afterWorkspaceSweep {
		if wsRoot, sibling, err := workspaceSiblingStash(); err == nil && sibling == root {
			info, err := os.Stat(wsRoot)
			sweptAlready = err == nil && info.IsDir()
		}
	}
	if s.store != nil && !sweptAlready {
		if _, err := s.store.SweepOrphanWorkspaces(ctx, root); err != nil {
			logging.From(ctx).Error("maintenance: removing the private workspace stash of a deleted conversation failed", "err", safe.LogSafe(err.Error()))
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, d := range entries {
		if !d.IsDir() {
			continue
		}
		convID := d.Name()
		if !filepath.IsLocal(convID) || strings.ContainsAny(convID, `/\`) {
			continue
		}
		if s.isParticipantWorkspaceActiveInMemory(convID, "") {
			continue
		}
		if s.beforeStashRecovery != nil {
			s.beforeStashRecovery(convID)
		}
		s.recoverIdleParticipantWorkspace(convID)
	}
}

// recoverIdleParticipantWorkspace finishes a swap an interrupted process left
// in convID's private stash, unless a participant's turn holds the workspace.
// The decision is made again under the conversation's swap lock: a turn
// swaps the owner's files out under that lock and is marked active before it
// lets go of it, until its restore under the same lock is done. So under the
// lock either a turn is active, and its swap is its own to undo, or no swap
// is under way and the markers on disk are an interrupted process's.
// Deciding from the unlocked check alone would undo the swap of a turn that
// started in between: the owner's attachments and skills would be put back
// into the participant's workspace, and the end of that turn would then
// delete the owner's skills and move the owner's attachments into the
// participant's stash.
func (s *Server) recoverIdleParticipantWorkspace(convID string) {
	defer s.workspaceSwapLocks.lock(convID)()
	if s.isParticipantWorkspaceActiveInMemory(convID, "") {
		return
	}
	stash, err := s.openConversationStash(convID, false)
	if err != nil || stash == nil {
		return
	}
	defer stash.Close()
	_ = recoverInterruptedParticipantWorkspace(convID, stash, s.stashOwner)
}

func (s *Server) isParticipantWorkspaceActive(convID, ownerEmail string) bool {
	if ownerEmail == "" {
		return false
	}
	if s.isParticipantWorkspaceActiveInMemory(convID, ownerEmail) {
		return true
	}
	stash, err := s.openConversationStash(convID, false)
	if err != nil {
		// The stash is there but cannot be opened (no file descriptor left,
		// its permissions): whether it holds a half-done swap cannot be told,
		// so the owner's private files count as swapped out, as when the
		// recovery below fails.
		return true
	}
	if stash == nil {
		return false // never stashed: nothing was swapped out
	}
	defer stash.Close()
	_, activeErr := stash.Stat("active-participant")
	_, phaseErr := stash.Stat("swap-phase")
	if activeErr != nil && phaseErr != nil {
		return false
	}
	// No participant turn is active in memory, so any active-participant or
	// swap-phase marker left on disk came from an interrupted earlier process.
	// Recover the owner's private workspace directories immediately before
	// serving the request; fail closed if recovery cannot complete.
	if err := recoverInterruptedParticipantWorkspace(convID, stash, s.stashOwner); err != nil {
		return true
	}
	return false
}

// workspaceShowsOwnPrivateFiles reports whether the conversation directory
// holds viewer's own attachments/ and user-skills/ right now, by the rule
// handleWorkspaceFile serves them from it: the owner's while no participant's
// turn has swapped them out, a participant's only during their own turn. The
// caller holds the swap lock while it reads them, so no swap changes that.
func (s *Server) workspaceShowsOwnPrivateFiles(conv *store.Conversation, viewer string) bool {
	if conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, viewer) {
		return !s.isParticipantWorkspaceActive(conv.ID, conv.UserEmail)
	}
	return s.isActiveParticipantUser(conv.ID, viewer)
}

// withCardPreviewFiles runs build under the conversation's swap lock, telling
// it whether the conversation directory holds viewer's own private files
// (workspaceShowsOwnPrivateFiles): a card shown after the turn that staged it
// inlines images from attachments/ and user-skills/ into its email preview
// only for the person whose files they are (summarizeApprovalInput).
func (s *Server) withCardPreviewFiles(conv *store.Conversation, viewer string, build func(ownPrivate bool)) {
	defer s.workspaceSwapLocks.lock(conv.ID)()
	build(s.workspaceShowsOwnPrivateFiles(conv, viewer))
}

// joinHeldPrivateWorkspace lets user read the conversation workspace as a
// turn (or approval) that holds it already sees it, when that view is the one
// activateTurnPrivateWorkspace would give user: the owner's, for the owner,
// or user's own, for a participant. It holds the swap lock until the returned
// unlock: every swap, and the release of a held workspace
// (restoreTurnPrivateWorkspace), happens under that lock, so the view cannot
// change while user reads it. The wait for that lock (another approval
// reading through a joined view holds it) ends with ctx, returning its error.
// ok is false when the workspace is not held or is held with someone else's
// view; the caller then activates its own.
func (s *Server) joinHeldPrivateWorkspace(ctx context.Context, conv *store.Conversation, user string) (unlock func(), ok bool, err error) {
	swapUnlock, err := s.workspaceSwapLocks.lockContext(ctx, conv.ID)
	if err != nil {
		return nil, false, err
	}
	if !s.heldViewIs(conv, user) {
		swapUnlock()
		return nil, false, nil
	}
	return swapUnlock, true, nil
}

// heldViewIs reports whether a turn (or approval) holds conv's workspace
// with the view user would be given: the owner's, for the owner, or user's
// own, for a participant. Read without the swap lock it is only a hint; under
// it (joinHeldPrivateWorkspace) the view cannot change.
func (s *Server) heldViewIs(conv *store.Conversation, user string) bool {
	s.inflightMu.Lock()
	_, held := s.activeWorkspaceUnlocks[conv.ID]
	participant := s.activeParticipantWorkspaces[conv.ID]
	s.inflightMu.Unlock()
	if !held {
		return false
	}
	if conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user) {
		return participant == ""
	}
	return participant != "" && pgtext.SameEmail(participant, user)
}

// activateTurnPrivateWorkspace isolates privateWorkspaceDirs (attachments/ and
// user-skills/) for the active turn's sender before attachments or user skills
// are staged into the conversation workspace. When a non-owner participant
// runs a turn, the owner's attachments/ and user-skills/ are moved out of the
// mounted workspace into the host-only control-plane stash and replaced with
// the participant's own staged attachments (if any from an earlier turn).
// Returns a non-nil error if isolation cannot be confirmed so the turn aborts
// rather than launching with another user's private workspace files present.
func (s *Server) activateTurnPrivateWorkspace(conv *store.Conversation, user string) error {
	if !validPrivateWorkspaceConv(conv) {
		return errors.New("invalid conversation id")
	}
	return s.activateLockedPrivateWorkspace(conv, user, s.workspaceLocks.lock(conv.ID))
}

// activateApprovalPrivateWorkspace is activateTurnPrivateWorkspace for an
// approved action: the wait for a turn that holds the workspace ends when ctx
// does (a Stop, or the approver losing access to the chat), and nothing is
// swapped once it has. allowed, when set, runs once the workspace lock is
// held and before anything is swapped or published; its error refuses the
// activation with nothing swapped.
func (s *Server) activateApprovalPrivateWorkspace(ctx context.Context, conv *store.Conversation, user string, allowed func() error) error {
	if !validPrivateWorkspaceConv(conv) {
		return errors.New("invalid conversation id")
	}
	unlock, err := s.workspaceLocks.lockContext(ctx, conv.ID)
	if err != nil {
		return err
	}
	if allowed != nil {
		if err := allowed(); err != nil {
			unlock()
			return err
		}
	}
	return s.activateLockedPrivateWorkspace(conv, user, unlock)
}

func validPrivateWorkspaceConv(conv *store.Conversation) bool {
	return conv != nil && conv.ID != "" && filepath.IsLocal(conv.ID) && !strings.ContainsAny(conv.ID, `/\`)
}

// activateLockedPrivateWorkspace is activateTurnPrivateWorkspace once the
// conversation's workspace lock is held; unlock releases it.
func (s *Server) activateLockedPrivateWorkspace(conv *store.Conversation, user string, unlock func()) error {
	swapUnlock := s.workspaceSwapLocks.lock(conv.ID)
	defer swapUnlock()
	stash, err := s.openConversationStash(conv.ID, false)
	if err != nil {
		unlock()
		return err
	}
	defer func() {
		if stash != nil {
			_ = stash.Close()
		}
	}()
	if err := recoverInterruptedParticipantWorkspace(conv.ID, stash, s.stashOwner); err != nil {
		unlock()
		return err
	}
	if conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user) {
		s.setParticipantWorkspaceActive(conv.ID, "", unlock)
		return nil
	}
	_ = s.takeParticipantWorkspacePurged(conv.ID, user)
	// The conversation directory is opened without following a symbolic link
	// and every move below goes through that open directory: the sandbox can
	// rename the directory and leave a link in its place, and the owner's
	// private files must neither be moved into wherever it points nor be
	// replaced by what is there.
	ws, err := tools.EnsureConversationDir(context.Background(), conv.ID)
	if err != nil {
		unlock()
		return err
	}
	defer ws.Close()
	if stash == nil {
		if stash, err = s.openConversationStash(conv.ID, true); err != nil {
			unlock()
			return err
		}
	}
	ownerStash, err := openStashDir(stash, "owner")
	if err != nil {
		unlock()
		return err
	}
	defer ownerStash.Close()
	// What an earlier move left in either directory goes first, once for the
	// swap (clearMoveLeftovers).
	for _, dir := range []*os.Root{ws.Root, ownerStash} {
		if err := clearMoveLeftovers(dir); err != nil {
			unlock()
			return err
		}
	}
	if err := stash.WriteFile("swap-phase", []byte("stashing-owner"), 0o600); err != nil {
		unlock()
		return err
	}
	s.setParticipantWorkspaceActive(conv.ID, user, unlock)
	for _, dirName := range privateWorkspaceDirs {
		if err := movePrivateDirIfPresent(context.Background(), ws.Root, dirName, ownerStash, dirName); err != nil {
			_ = rollbackOwnerStash(ws.Root, stash)
			s.clearParticipantWorkspaceActive(conv.ID)
			return fmt.Errorf("stash owner %s: %w", dirName, err)
		}
	}
	if err := stash.WriteFile("active-participant", []byte(pgtext.EmailKey(user)), 0o600); err != nil {
		_ = rollbackOwnerStash(ws.Root, stash)
		s.clearParticipantWorkspaceActive(conv.ID)
		return err
	}
	_ = stash.Remove("swap-phase")
	if err := restoreParticipantAttachments(ws.Root, stash, user); err != nil {
		_ = restoreParticipantWorkspaceToOwner(ws.Root, stash, user)
		s.clearParticipantWorkspaceActive(conv.ID)
		return fmt.Errorf("restore participant attachments: %w", err)
	}
	return nil
}

// restoreTurnPrivateWorkspace removes a non-owner participant's materialized
// user-skills/, stashes their staged attachments/ outside the mounted
// workspace, and restores the conversation owner's attachments/ and
// user-skills/ before the turn lock is released. A conversation directory that
// has become a symbolic link is not followed: the owner's files then stay in
// the host-only stash, and the next activation retries the restore.
func (s *Server) restoreTurnPrivateWorkspace(conv *store.Conversation, user string) {
	if conv == nil || conv.ID == "" || !filepath.IsLocal(conv.ID) || strings.ContainsAny(conv.ID, `/\`) {
		return
	}
	swapUnlock := s.workspaceSwapLocks.lock(conv.ID)
	defer swapUnlock()
	if conv.UserEmail != "" && !pgtext.SameEmail(conv.UserEmail, user) {
		if ws, werr := tools.EnsureConversationDir(context.Background(), conv.ID); werr == nil {
			participant := s.stashOwner(user)
			// A stash that cannot be opened stays nil: the participant's skills
			// still leave the workspace, and the restore stops there.
			stash, _ := s.openConversationStash(conv.ID, participant != "")
			_ = restoreParticipantWorkspaceToOwner(ws.Root, stash, participant)
			if stash != nil {
				_ = stash.Close()
			}
			_ = ws.Close()
		}
		if s.takeParticipantWorkspacePurged(conv.ID, user) {
			if stash, err := s.openConversationStash(conv.ID, false); err == nil && stash != nil {
				_ = removePrivateTree(stash, filepath.Join("participants", participantDigest(user)))
				_ = stash.Close()
			}
		}
	}
	s.clearParticipantWorkspaceActive(conv.ID)
}

// recoverInterruptedParticipantWorkspace finishes a swap an earlier process
// left half done in the conversation's opened stash (openConversationStash;
// nil when it has none, which leaves nothing to do). The conversation
// directory is opened (created if missing, never followed if it is a symbolic
// link) only when there is something to move back into it. stashFor, when
// set, names who the participant's staged files go back to
// (Server.stashOwner: "" removes them instead).
func recoverInterruptedParticipantWorkspace(convID string, stash *os.Root, stashFor func(email string) string) error {
	if stash == nil {
		return nil
	}
	raw, err := stash.ReadFile("active-participant")
	if err == nil {
		ws, werr := tools.EnsureConversationDir(context.Background(), convID)
		if werr != nil {
			return werr
		}
		defer ws.Close()
		participant := strings.TrimSpace(string(raw))
		if stashFor != nil {
			participant = stashFor(participant)
		}
		return restoreParticipantWorkspaceToOwner(ws.Root, stash, participant)
	}
	if !os.IsNotExist(err) {
		return err
	}
	// If active-participant is absent, any swap interrupted during
	// "stashing-owner" (before participant files entered the workspace) or
	// during "restoring-owner" (after participant files were already
	// cleared/stashed) only has owner files in the workspace and/or ownerStash.
	// Nothing to recover — no phase marker and no owner files waiting in the
	// stash — means the conversation directory is not opened at all (an
	// empty owner/ left by an earlier version is removed).
	_, phaseErr := stash.Stat("swap-phase")
	ownerEntries, ownerErr := fs.ReadDir(stash.FS(), "owner")
	if phaseErr != nil && (errors.Is(ownerErr, fs.ErrNotExist) || (ownerErr == nil && len(ownerEntries) == 0)) {
		if ownerErr == nil {
			_ = stash.Remove("owner") // only if empty
		}
		return nil
	}
	// owner/ has entries, or cannot be read: the rollback below moves them
	// back, or fails and the caller is told.
	ws, err := tools.EnsureConversationDir(context.Background(), convID)
	if err != nil {
		return err
	}
	defer ws.Close()
	return rollbackOwnerStash(ws.Root, stash)
}

// restoreParticipantAttachments moves a participant's earlier staged
// attachments from the opened stash into the opened conversation directory.
// The caller has cleared the conversation directory of an earlier move's
// leftovers; the participant's stash is cleared here.
func restoreParticipantAttachments(ws, stash *os.Root, participantEmail string) error {
	part, err := openStashDirIfPresent(stash, filepath.Join("participants", participantDigest(participantEmail)))
	if err != nil || part == nil {
		return err
	}
	defer part.Close()
	if err := clearMoveLeftovers(part); err != nil {
		return err
	}
	return movePrivateDirIfPresent(context.Background(), part, uploadsDir, ws, uploadsDir)
}

// restoreParticipantWorkspaceToOwner ends a participant's swap: their user
// skills are removed, their staged attachments go to their tree in the opened
// stash (or are removed when participantEmail is ""), and the owner's files
// come back (rollbackOwnerStash). A nil stash (none exists, or it could not be
// opened) has nowhere to keep a participant's attachments, so they stay where
// they are and an error is returned to the caller. A directory the sandbox
// made read-only does not stop either removal (removePrivateTree). What an
// earlier move left in the participant's stash is cleared before their
// attachments go there, and the conversation directory and the owner's
// stash are cleared by rollbackOwnerStash: each once for the swap.
func restoreParticipantWorkspaceToOwner(ws, stash *os.Root, participantEmail string) error {
	if err := removePrivateTree(ws, userSkillsRoot); err != nil {
		return err
	}
	if participantEmail != "" {
		if stash == nil {
			return errors.New("no private stash to keep the participant's attachments in")
		}
		part, err := openStashDir(stash, filepath.Join("participants", participantDigest(participantEmail)))
		if err != nil {
			return err
		}
		err = clearMoveLeftovers(part)
		if err == nil {
			err = movePrivateDirIfPresent(context.Background(), ws, uploadsDir, part, uploadsDir)
		}
		_ = part.Close()
		if err != nil {
			return err
		}
	} else if err := removePrivateTree(ws, uploadsDir); err != nil {
		return err
	}
	if stash == nil {
		return nil // no stash: no marker to clear and no owner files to bring back
	}
	_ = stash.WriteFile("swap-phase", []byte("restoring-owner"), 0o600)
	if err := stash.Remove("active-participant"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return rollbackOwnerStash(ws, stash)
}

// rollbackOwnerStash moves the owner's private directories from owner/ in
// the opened stash back into the conversation directory, clears the swap
// markers and removes the emptied owner/. What an interrupted move left in
// either directory goes first (clearMoveLeftovers): the rest of a source
// whose copy was already in place, or a partial copy.
//
// A stashed directory always comes back, over whatever the conversation
// directory holds at its name (movePrivateDirIfPresent removes that first):
// the stashed one is the owner's, and the other is not newer owner files.
// It is either the sandbox's own — a sandbox process that outlives the
// participant's turn (the persistent REPL keeps one across turns, and a pod
// can still run briefly after it is deleted) can make an attachments/ there
// once the participant's has left — or, after a move across filesystems cut
// short between its two renames (moveEntryBetween), a copy with the same
// files as the stashed one. The owner cannot have changed it since: while a
// swap is unfinished, every owner turn and every request for the workspace's
// files runs this recovery first. Kept in its place, the sandbox's directory
// would stand in for the owner's, and the next participant turn would move
// it over the owner's stashed one. A nil stash has nothing to bring back.
func rollbackOwnerStash(ws, stash *os.Root) error {
	if stash == nil {
		return nil
	}
	ownerStash, err := openStashDirIfPresent(stash, "owner")
	if err != nil {
		return err
	}
	if ownerStash != nil {
		defer ownerStash.Close()
	}
	if err := clearMoveLeftovers(ws); err != nil {
		return err
	}
	if ownerStash != nil {
		if err := clearMoveLeftovers(ownerStash); err != nil {
			return err
		}
		for _, dirName := range privateWorkspaceDirs {
			if _, err := ownerStash.Lstat(dirName); err != nil {
				continue
			}
			if err := movePrivateDirIfPresent(context.Background(), ownerStash, dirName, ws, dirName); err != nil {
				return err
			}
		}
	}
	if err := stash.Remove("active-participant"); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := stash.Remove("swap-phase"); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Leave no empty owner/ behind: an empty one would send every later
	// recovery check into opening the conversation directory for nothing.
	_ = stash.Remove("owner") // only if empty
	return nil
}

// openStashDir creates (if missing) and opens the directory name inside the
// opened stash.
func openStashDir(stash *os.Root, name string) (*os.Root, error) {
	if err := stash.MkdirAll(name, 0o750); err != nil {
		return nil, err
	}
	return stash.OpenRoot(name)
}

// openStashDirIfPresent opens the directory name inside the opened stash, or
// returns nil when it does not exist.
func openStashDirIfPresent(stash *os.Root, name string) (*os.Root, error) {
	r, err := stash.OpenRoot(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return r, err
}

// movePrivateDirIfPresent moves the directory srcName inside src to dstName
// inside dst, replacing whatever dst held there. Both names are single path
// components, and each side is a directory already opened by its caller —
// the conversation side without following a symbolic link — so the move can
// land nowhere else. A non-directory at srcName (a file, or a symbolic link
// the sandbox planted) is removed, never followed or moved. The move itself
// is moveEntryBetween's. What an earlier move left in either directory is
// the caller's to clear (clearMoveLeftovers), once for the swap.
func movePrivateDirIfPresent(ctx context.Context, src *os.Root, srcName string, dst *os.Root, dstName string) error {
	info, err := src.Lstat(srcName)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return src.RemoveAll(srcName)
	}
	if err := removePrivateTree(dst, dstName); err != nil {
		return err
	}
	return moveEntryBetween(ctx, src, srcName, info, dst, dstName)
}

// moveTempPrefix begins the name a move across filesystems gives what it has
// not finished with, beside the entry it moves: the copy being written, and
// the source on its way out once its copy is in place (moveEntryBetween).
// The full name is the prefix and 16 random hex digits (isMoveTempName), so
// it is no name a person picked, and a move never replaces or removes an
// entry it did not make. Neither is ever the only copy of anything, so the
// next swap, recovery or chat transfer that moves through its directory
// removes it (clearMoveLeftovers). One can hold anyone's private files and
// sit in the conversation directory, which the sandbox mounts and the
// workspace routes serve, so every name with the prefix is private and never
// served (isMoveLeftoverPath).
const moveTempPrefix = ".fleet-move-"

// newMoveTempName returns a fresh name for a move's copy or source in
// transit: moveTempPrefix and 16 random hex digits. A test replaces it to
// make the name one already taken.
var newMoveTempName = func() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return moveTempPrefix + hex.EncodeToString(b[:]), nil
}

// isMoveTempName reports whether name is one newMoveTempName makes:
// moveTempPrefix and exactly 16 lowercase hex digits.
func isMoveTempName(name string) bool {
	rest, ok := strings.CutPrefix(name, moveTempPrefix)
	if !ok || len(rest) != 16 {
		return false
	}
	for _, c := range rest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isMoveLeftoverPath reports whether the slash-separated rel is, or is inside,
// a name that begins with moveTempPrefix, at any depth: a move's copy or
// source in transit, or a name made to look like one.
func isMoveLeftoverPath(rel string) bool {
	return strings.HasPrefix(rel, moveTempPrefix) || strings.Contains(rel, "/"+moveTempPrefix)
}

// clearMoveLeftovers is removeMoveLeftovers. A swap, a recovery and a chat
// transfer each call it once for every directory they move through, before
// the first move; a test replaces it to count those calls.
var clearMoveLeftovers = removeMoveLeftovers

// removeMoveLeftovers removes from the directory root every entry an earlier
// move left there (isMoveTempName): a partial copy, or the rest of a source
// whose copy was already in place. Nothing else is touched. Every move runs
// under the conversation's swap lock, so none is in progress. A leftover that
// cannot be removed is an error: in the conversation directory it would hold
// private files where the next turn can read them.
func removeMoveLeftovers(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		if !isMoveTempName(name) {
			continue
		}
		if err := removePrivateTree(root, name); err != nil {
			return err
		}
	}
	return nil
}

// A move between the conversation directory and the stash
// (movePrivateDirIfPresent, and the chat transfer's moveAcrossVolumes) is a
// rename. When the two are on different filesystems (the Helm chart keeps
// them on separate claims) the rename fails with EXDEV, and only then is the
// entry copied instead (copyEntryBetween, copyDirBetween); any other failure
// is returned. The copy keeps what the rename keeps, as far as a copy can:
//
//   - A symbolic link is recreated as a link with the same target text
//     (copyLinkBetween). It is read and made, never followed, and its target
//     is not judged: a rename would have kept it whatever it names, and
//     whatever reads it afterwards treats it as it would the renamed link
//     (the workspace file route, for one, follows a link only while it stays
//     inside the directory it opened).
//   - Files and directories keep their permission bits, set once the entry
//     is written, so the umask cannot narrow them and a read-only directory
//     is still filled. setuid, setgid and sticky bits are dropped (a rename
//     keeps them). A source file or directory its owner cannot read (the
//     sandbox can chmod its own files) gets owner read, and search for a
//     directory, while it is copied, then its own bits back (readForCopy),
//     so a rename that could move it is never replaced by a copy that
//     cannot. The copy is owned by the server's uid, which is the
//     sandbox's own (podman's keep-id mapping, the chart's runAsUser), so the
//     sandbox can use it as it could the original.
//   - Owner bits are added only through the opened directories, with
//     os.Root.Chmod, and only after an Lstat found a directory or a regular
//     file at the name. os.Root.Chmod never leaves its directory, but it
//     follows a symbolic link that stays inside it: an entry swapped for such
//     a link between the Lstat and the chmod would have the link's target, in
//     the same tree, given the owner bits instead. A process that stops
//     between adding owner bits (readForCopy, renameDirBetween) and putting
//     the old ones back leaves the source with the added bits.
//   - Names in the tree that are hard links to one file stay hard links to
//     one file. A file also linked from outside the tree arrives as a file of
//     its own: a hard link cannot span two filesystems.
//   - The holes of a sparse file stay holes (copyFileData).
//   - Modification times are not kept.
//   - A FIFO, socket or device node holds no data and is not recreated:
//     copyEntryBetween refuses one, and copyDirBetween leaves it out of the
//     tree and logs one warning that counts and names what it left out.
//
// The copy is written under a name of its own beside the destination, and
// the source goes only once its copy is in place under its final name: it
// leaves in one rename, to a name of its own, before anything in it is
// deleted (moveTempPrefix). So a move cut short — an error, a crash — leaves
// the whole source (and perhaps a partial copy beside the destination), the
// whole destination (and perhaps the rest of the source beside where it
// was), or, between the two renames, both whole; never a partly deleted tree
// under its own name that a retry would copy over the only whole one. No
// rename of a move replaces an entry already there (renameNoReplace).

// moveEntryBetween moves srcName inside src (info is its Lstat) to dstName
// inside dst, which must not exist. Across filesystems the copy is written
// under a fresh moveTempPrefix name in dst and renamed into place, and the
// source is then renamed aside, to another such name, and removed
// (removeMovedSource).
func moveEntryBetween(ctx context.Context, src *os.Root, srcName string, info fs.FileInfo, dst *os.Root, dstName string) error {
	var err error
	if info.IsDir() {
		err = renameDirBetween(src, srcName, info, dst, dstName)
	} else {
		err = moveRename(src, srcName, dst, dstName)
	}
	if !errors.Is(err, syscall.EXDEV) {
		return err // nil when the rename did the move
	}
	tmp, err := newMoveTempName()
	if err != nil {
		return err
	}
	if err := copyEntryBetween(ctx, src, srcName, dst, tmp); err != nil {
		// The copy makes tmp with Mkdir, O_EXCL or symlinkat, each of which
		// refuses a name already there, and everything below tmp is new. So
		// EEXIST means tmp was taken: it is not this copy's, and stays. (A
		// partial copy that stays with it goes with the next swap's
		// leftovers, clearMoveLeftovers.)
		if !errors.Is(err, fs.ErrExist) {
			_ = removePrivateTree(dst, tmp) // a partial copy, whatever modes it reached
		}
		return err
	}
	if err := renameNoReplace(dst, tmp, dst, dstName); err != nil {
		_ = removePrivateTree(dst, tmp)
		return err
	}
	if !info.IsDir() {
		return src.Remove(srcName) // one unlink: nothing is left half removed
	}
	aside, err := newMoveTempName()
	if err != nil {
		return err
	}
	if err := renameNoReplace(src, srcName, src, aside); err != nil {
		return err
	}
	return removeMovedSource(src, aside)
}

// removeMovedSource removes a moved directory's source once it is out of the
// way; a test replaces it to cut the removal short.
var removeMovedSource = removePrivateTree

// moveRename is the rename movePrivateDirIfPresent and moveAcrossVolumes try
// first (renameBetween); a test replaces it to run the copy that follows a
// rename across filesystems.
var moveRename = renameBetween

// renameBetween is the first try of a move: renameNoReplace.
func renameBetween(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	return renameNoReplace(src, srcName, dst, dstName)
}

// renameNoReplace renames srcName in src to dstName in dst on the two open
// directories, and fails with EEXIST rather than replace an entry at dstName
// (renameat2's RENAME_NOREPLACE on Linux, renameatx_np's RENAME_EXCL on
// macOS). Neither name's last component is followed. On a filesystem without
// that rename (NFS, for one) dstName is checked just before a plain
// renameat(2). Every move runs under the conversation's swap lock, so no
// other move makes dstName in between, but the sandbox does not take that
// lock: in the conversation directory, what it makes at dstName in that
// window is replaced if renameat(2) can replace it, an empty directory where
// a directory is moved (the swap moves only directories), a file where a
// file is (the chat transfer's attachments). Only something the sandbox
// makes in that window is lost, and the sandbox can as well remove or
// overwrite it itself.
func renameNoReplace(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	sf, err := src.Open(".")
	if err != nil {
		return err
	}
	defer sf.Close()
	df, err := dst.Open(".")
	if err != nil {
		return err
	}
	defer df.Close()
	err = renameatNoReplace(int(sf.Fd()), srcName, int(df.Fd()), dstName)
	if !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	if _, err := dst.Lstat(dstName); err == nil {
		return &os.LinkError{Op: "rename", Old: srcName, New: dstName, Err: fs.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return unix.Renameat(int(sf.Fd()), srcName, int(df.Fd()), dstName)
}

// renameatNoReplace is the platform's rename that refuses to replace
// (renameatNoReplaceSys), which answers errors.ErrUnsupported where the
// platform or the filesystem has none; a test replaces it to run the check
// made then.
var renameatNoReplace = renameatNoReplaceSys

// modeBits are the bits chmod sets: permissions, setuid, setgid and sticky.
const modeBits = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

// renameDirBetween is moveRename for the directory srcName (info is its
// Lstat). A directory that changes parent needs write permission on itself
// (rename(2) rewrites its ".." entry), so one without owner write — the
// sandbox can make its own directory read-only — gets it for the rename and
// its own mode back afterwards, at whichever name it then has.
func renameDirBetween(src *os.Root, srcName string, info fs.FileInfo, dst *os.Root, dstName string) error {
	mode := info.Mode() & modeBits
	if mode&0o200 != 0 {
		return moveRename(src, srcName, dst, dstName)
	}
	if err := src.Chmod(srcName, mode|0o200); err != nil {
		return err
	}
	err := moveRename(src, srcName, dst, dstName)
	at, name := src, srcName
	if err == nil {
		at, name = dst, dstName
	}
	if now, lerr := at.Lstat(name); lerr == nil && now.IsDir() {
		_ = at.Chmod(name, mode) // best effort: left as is, it only keeps the owner's write bit
	}
	return err
}

// removePrivateTree removes name inside root (a path in it) and everything
// below it, also when the sandbox made a directory in it read-only or
// unsearchable: rmtree.RemoveAll, the one removal of every tree the sandbox
// may have written.
func removePrivateTree(root *os.Root, name string) error {
	return rmtree.RemoveAll(root, name)
}

// readForCopy gives name inside dir (info is its Lstat) — a regular file, or
// a directory — the owner read permission, and for a directory search, that
// copying it needs, if it lacks them, and returns the undo that puts its own
// bits back, whether the copy then works or not. The sandbox runs as the
// files' owner and can chmod them; a rename moves such an entry as it moves
// any other.
func readForCopy(dir *os.Root, name string, info fs.FileInfo) (func(), error) {
	need := fs.FileMode(0o400)
	if info.IsDir() {
		need = 0o500
	}
	mode := info.Mode() & modeBits
	if mode&need == need {
		return func() {}, nil
	}
	if err := chmodForCopy(dir, name, mode|need); err != nil {
		return nil, err
	}
	return func() { _ = chmodForCopy(dir, name, mode) }, nil
}

// chmodForCopy is the chmod with which the copy adds owner read and search
// to a source entry (readForCopy, treeCopy.entry) and takes them back; a test
// replaces it to make one fail, or do nothing.
var chmodForCopy = func(dir *os.Root, name string, mode fs.FileMode) error {
	return dir.Chmod(name, mode)
}

// copyEntryBetween copies srcName inside src — a regular file, a directory
// tree or a symbolic link — to dstName inside dst (copyFileBetween,
// copyDirBetween, copyLinkBetween). Anything else is refused.
func copyEntryBetween(ctx context.Context, src *os.Root, srcName string, dst *os.Root, dstName string) error {
	info, err := src.Lstat(srcName)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		return copyDirBetween(ctx, src, srcName, dst, dstName)
	case info.Mode().IsRegular():
		return copyFileBetween(src, srcName, dst, dstName)
	case info.Mode()&fs.ModeSymlink != 0:
		return copyLinkBetween(src, srcName, dst, dstName)
	default:
		return &fs.PathError{Op: "copy", Path: srcName, Err: tools.ErrNotRegularFile}
	}
}

// copyLinkBetween recreates the symbolic link srcName inside src as dstName
// inside dst, with the same target text. The link is read (readlinkat) and
// made (symlinkat) without being followed. dstName must not exist: symlinkat
// refuses any entry already there.
func copyLinkBetween(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	target, err := src.Readlink(srcName)
	if err != nil {
		return err
	}
	return dst.Symlink(target, dstName)
}

// copyFileBetween copies the regular file srcName inside src to a new file
// dstName inside dst with the source's permission bits and holes
// (copyFileData), opening the source with no link followed. dstName must not
// exist: it is created with O_EXCL, which refuses any entry already there, a
// symbolic link included.
func copyFileBetween(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	info, err := src.Lstat(srcName)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &fs.PathError{Op: "copy", Path: srcName, Err: tools.ErrNotRegularFile}
	}
	undo, err := readForCopy(src, srcName, info)
	if err != nil {
		return err
	}
	defer undo()
	in, opened, err := tools.OpenNoFollow(src, srcName)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := dst.OpenFile(dstName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	// The size of the file as opened: it can have changed since the Lstat,
	// whose mode, from before readForCopy, is the one the copy gets.
	if err := copyFileData(out, in, opened.Size()); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(info.Mode().Perm()); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// copyFileData copies the first size bytes of in to out, both at offset 0,
// writing only the ranges lseek reports as data (SEEK_DATA, SEEK_HOLE) and
// then extending out to size. A hole stays a hole instead of being written
// out as zeros, so a file that claims a terabyte and holds a few blocks takes
// a few blocks on the other filesystem too, as it did before the move. A
// filesystem that cannot tell holes from data reports the whole file as
// data; one that refuses SEEK_DATA outright gets a plain copy.
func copyFileData(out, in *os.File, size int64) error {
	for off := int64(0); off < size; {
		data, err := in.Seek(off, unix.SEEK_DATA)
		if errors.Is(err, syscall.ENXIO) {
			break // no data from off on: the rest is one hole
		}
		if err != nil {
			if off == 0 && errors.Is(err, syscall.EINVAL) {
				_, err = io.Copy(out, in)
				return err
			}
			return err
		}
		end, err := in.Seek(data, unix.SEEK_HOLE)
		if err != nil {
			return err
		}
		if end > size {
			end = size
		}
		if _, err := in.Seek(data, io.SeekStart); err != nil {
			return err
		}
		if _, err := out.Seek(data, io.SeekStart); err != nil {
			return err
		}
		if _, err := io.CopyN(out, in, end-data); err != nil {
			return err
		}
		off = end
	}
	return out.Truncate(size)
}

// copyDirBetween copies the tree srcName inside src to a new directory
// dstName inside dst: directories and regular files with their permission
// bits, hard links among its files as hard links, symbolic links as links
// with the same target (copyLinkBetween). dstName must not exist: it is
// created with Mkdir, which refuses any entry already there, a symbolic link
// included, and the copy is written through that new directory, opened
// without following a link. Each source directory is opened through its
// parent with no link followed (tools.WalkNoFollow, which also walks names
// that are not UTF-8), and each file is opened with no link followed. A FIFO,
// socket or device node is left out, and one warning counts and names them.
func copyDirBetween(ctx context.Context, src *os.Root, srcName string, dst *os.Root, dstName string) error {
	top, err := src.Lstat(srcName)
	if err != nil {
		return err
	}
	if !top.IsDir() {
		return &fs.PathError{Op: "copy", Path: srcName, Err: tools.ErrWorkspaceDirLink}
	}
	undoTop, err := readForCopy(src, srcName, top)
	if err != nil {
		return err
	}
	defer undoTop() // runs last: the bits below are put back through it
	from, err := tools.OpenSubdirNoFollow(src, srcName)
	if err != nil {
		return err
	}
	defer from.Close()
	if err := dst.Mkdir(dstName, 0o700); err != nil {
		return err
	}
	to, err := tools.OpenSubdirNoFollow(dst, dstName)
	if err != nil {
		return err
	}
	defer to.Close()
	c := &treeCopy{to: to, dirs: []dirPerm{{".", top.Mode().Perm()}}}
	defer func() {
		// The deepest first: each is reached through its parents, which
		// still have their owner read and search.
		for i := len(c.opened) - 1; i >= 0; i-- {
			_ = chmodForCopy(from, c.opened[i].rel, c.opened[i].perm)
		}
	}()
	if err := tools.WalkNoFollow(from, c.entry); err != nil {
		return err
	}
	if len(c.leftOut) > 0 {
		shown := c.leftOut[:min(len(c.leftOut), 5)]
		logging.From(ctx).Warn("workspace: FIFOs, sockets or device nodes were left out of a private directory copied across filesystems",
			"dir", safe.LogSafe(filepath.Clean(from.Name())), "count", len(c.leftOut), "names", safe.LogSafe(strings.Join(shown, ", ")))
	}
	// Each directory gets its bits once everything in it is written, the
	// deepest first: one made read-only or unsearchable earlier would refuse
	// what is still to be written below it.
	for i := len(c.dirs) - 1; i >= 0; i-- {
		if err := to.Chmod(c.dirs[i].rel, c.dirs[i].perm); err != nil {
			return err
		}
	}
	return nil
}

// treeCopy is one copyDirBetween walk: where it writes, the directories whose
// bits are set once their contents are in, the source directories given
// owner read and search to be walked (with the bits they get back), the files
// with more than one link by inode number (the copy's first name for each),
// and the names it left out.
type treeCopy struct {
	to      *os.Root
	dirs    []dirPerm
	opened  []dirPerm
	linked  map[uint64][]copiedFile
	leftOut []string
}

type dirPerm struct {
	rel  string
	perm fs.FileMode
}

type copiedFile struct {
	info fs.FileInfo
	rel  string
}

// entry copies one walked entry (tools.WalkNoFollowFunc).
func (c *treeCopy) entry(rel string, d fs.DirEntry, parent *os.Root, err error) error {
	if err != nil {
		return err // a directory that cannot be copied fails the move; nothing is dropped
	}
	switch {
	case d.IsDir():
		info, err := parent.Lstat(d.Name())
		if err != nil {
			return err
		}
		c.dirs = append(c.dirs, dirPerm{rel, info.Mode().Perm()})
		if mode := info.Mode() & modeBits; mode&0o500 != 0o500 {
			// The walk opens it next; its bits come back once the walk is done.
			if err := chmodForCopy(parent, d.Name(), mode|0o500); err != nil {
				return err
			}
			c.opened = append(c.opened, dirPerm{rel, mode})
		}
		return c.to.Mkdir(rel, 0o700)
	case d.Type().IsRegular():
		return c.file(rel, d.Name(), parent)
	case d.Type()&fs.ModeSymlink != 0:
		return copyLinkBetween(parent, d.Name(), c.to, rel)
	default:
		c.leftOut = append(c.leftOut, rel)
		return nil
	}
}

// file copies the regular file name inside parent to rel, or, when it is
// another name of a file already copied (os.SameFile), links rel to that
// copy, as the rename would have kept them one file.
func (c *treeCopy) file(rel, name string, parent *os.Root) error {
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink < 2 {
		return copyFileBetween(parent, name, c.to, rel)
	}
	for _, f := range c.linked[st.Ino] {
		if os.SameFile(f.info, info) {
			return c.to.Link(f.rel, rel)
		}
	}
	if err := copyFileBetween(parent, name, c.to, rel); err != nil {
		return err
	}
	if c.linked == nil {
		c.linked = make(map[uint64][]copiedFile)
	}
	c.linked[st.Ino] = append(c.linked[st.Ino], copiedFile{info, rel})
	return nil
}
