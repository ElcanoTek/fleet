package httpapi

// Settings → General, "Approve from Slack": the signed-in half of linking a
// chat app (docs/SLACK-APPROVALS.md).

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ElcanoTek/fleet/internal/messenger"
	"github.com/ElcanoTek/fleet/internal/store"
)

// approvalMessengerStatus is one connected app as the signed-in person sees it.
type approvalMessengerStatus struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Available is false while fleet cannot reach the app with its credential.
	Available     bool   `json:"available"`
	Linked        bool   `json:"linked"`
	MemberName    string `json:"member_name,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	Language      string `json:"language,omitempty"`
	Muted         bool   `json:"muted"`
}

func (m *approvalMessenger) status(ctx context.Context, user string) (approvalMessengerStatus, error) {
	out := approvalMessengerStatus{Name: m.ch.Name(), Label: m.ch.Label()}
	wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ws, werr := m.ch.Workspace(wctx)
	out.Available = werr == nil
	if out.Available {
		out.WorkspaceName = ws.Name
	}
	link, err := m.store().MessengerLinkForAccount(ctx, m.ch.Name(), user)
	if err != nil {
		return out, err
	}
	// A link into a workspace fleet is no longer connected to does nothing.
	if link != nil && (!out.Available || link.WorkspaceID == ws.ID) {
		out.Linked, out.Muted, out.Language, out.WorkspaceName = true, link.Muted, link.Language, link.WorkspaceName
		out.MemberName = link.MemberName
		if out.MemberName == "" {
			out.MemberName = link.MemberID
		}
	}
	return out, nil
}

// linkedToMessenger reports whether user has linked any connected chat app. A
// failed read is a no: it only decides whether an open chat looks for answers.
func (s *Server) linkedToMessenger(ctx context.Context, user string) bool {
	for _, m := range s.messengers {
		if m.store() == nil {
			continue
		}
		if link, err := m.store().MessengerLinkForAccount(ctx, m.ch.Name(), user); err == nil && link != nil {
			return true
		}
	}
	return false
}

// handleApprovalMessengers serves GET /approval-messengers: the connected chat
// apps, [] when there is none (the settings row is then not shown).
func (s *Server) handleApprovalMessengers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	list := []approvalMessengerStatus{}
	for _, m := range s.messengers {
		if m.store() == nil {
			continue
		}
		st, err := m.status(r.Context(), userFromCtx(r.Context()))
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		list = append(list, st)
	}
	writeJSON(w, r, map[string]any{"messengers": list})
}

func (s *Server) messengerOr404(w http.ResponseWriter, r *http.Request) *approvalMessenger {
	for _, m := range s.messengers {
		if m.ch.Name() == r.PathValue("name") && m.store() != nil {
			return m
		}
	}
	http.Error(w, "this chat app is not connected", http.StatusNotFound)
	return nil
}

// handleApprovalMessenger serves PUT (mute, message language) and DELETE
// (unlink) on /approval-messengers/{name}.
func (s *Server) handleApprovalMessenger(w http.ResponseWriter, r *http.Request) {
	m := s.messengerOr404(w, r)
	if m == nil {
		return
	}
	user := userFromCtx(r.Context())
	switch r.Method {
	case http.MethodPut:
		var body struct {
			Muted    *bool   `json:"muted"`
			Language *string `json:"language"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		if body.Language != nil {
			lang := messenger.Language(*body.Language)
			body.Language = &lang
		}
		found, err := m.store().UpdateMessengerLink(r.Context(), m.ch.Name(), user, body.Muted, body.Language)
		if err != nil {
			writeInternalError(w, r, err)
			return
		}
		if !found {
			http.Error(w, "your account is not linked", http.StatusConflict)
			return
		}
	case http.MethodDelete:
		if _, err := m.store().DeleteMessengerLink(r.Context(), m.ch.Name(), user); err != nil {
			writeInternalError(w, r, err)
			return
		}
		m.kick() // waiting messages lose their buttons
	default:
		w.Header().Set("Allow", "PUT, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, err := m.status(r.Context(), user)
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	writeJSON(w, r, st)
}

// handleApprovalMessengerCode serves POST /approval-messengers/{name}/code: a
// new single-use code for the signed-in account, as the command to type in the
// app. Asking again replaces the last one.
func (s *Server) handleApprovalMessengerCode(w http.ResponseWriter, r *http.Request) {
	m := s.messengerOr404(w, r)
	if m == nil {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Language string `json:"language"`
	}
	if !decodeOptionalJSONBody(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	ws, err := m.ch.Workspace(ctx)
	if err != nil {
		http.Error(w, "the chat app cannot be reached; try again in a moment", http.StatusServiceUnavailable)
		return
	}
	code, err := newLinkCode()
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	expires := time.Now().Add(messengerLinkCodeTTL).Unix()
	err = m.store().CreateMessengerLinkCode(ctx, m.ch.Name(), ws.ID, userFromCtx(r.Context()), linkCodeHash(m.ch.Name(), code), messenger.Language(body.Language), expires)
	if errors.Is(err, store.ErrMessengerAccountLinked) {
		http.Error(w, "your account is already linked", http.StatusConflict)
		return
	}
	if err != nil {
		writeInternalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, r, map[string]any{"command": m.ch.Command("link " + code), "expires_at": expires})
}
