package store

import (
	"context"
	"errors"
	"testing"
)

// TestTitleLocking pins the #302 contract: the auto-titler (UpdateTitle) may
// retitle a conversation until the user manually renames it (RenameTitle), which
// locks the title; after that UpdateTitle is a no-op returning ErrTitleLocked,
// while a further manual rename still wins.
func TestTitleLocking(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()
	c, _ := s.CreateConversation(ctx, "u@x.com", "initial", "victoria", "", false)

	// Auto-title works while unlocked.
	if err := s.UpdateTitle(ctx, "u@x.com", c.ID, "auto title"); err != nil {
		t.Fatalf("UpdateTitle (unlocked): %v", err)
	}
	got, _ := s.Get(ctx, "u@x.com", c.ID)
	if got.Title != "auto title" || got.TitleLocked {
		t.Fatalf("after auto-title: %+v", got)
	}

	// Manual rename sets the title AND locks it.
	if err := s.RenameTitle(ctx, "u@x.com", c.ID, "my name"); err != nil {
		t.Fatalf("RenameTitle: %v", err)
	}
	got, _ = s.Get(ctx, "u@x.com", c.ID)
	if got.Title != "my name" || !got.TitleLocked {
		t.Fatalf("after manual rename: %+v", got)
	}

	// Auto-title is now refused and leaves the manual name untouched.
	if err := s.UpdateTitle(ctx, "u@x.com", c.ID, "robot retitle"); !errors.Is(err, ErrTitleLocked) {
		t.Errorf("UpdateTitle on locked title: want ErrTitleLocked, got %v", err)
	}
	if got, _ = s.Get(ctx, "u@x.com", c.ID); got.Title != "my name" {
		t.Errorf("locked title was overwritten: %q", got.Title)
	}

	// A further manual rename still wins (and stays locked).
	if err := s.RenameTitle(ctx, "u@x.com", c.ID, "my name 2"); err != nil {
		t.Fatalf("second RenameTitle: %v", err)
	}
	if got, _ = s.Get(ctx, "u@x.com", c.ID); got.Title != "my name 2" || !got.TitleLocked {
		t.Errorf("after second rename: %+v", got)
	}

	// Cross-user rename is rejected.
	if err := s.RenameTitle(ctx, "intruder@x.com", c.ID, "hax"); err == nil {
		t.Error("foreign RenameTitle should fail")
	}
}

// TestCreateWithLockedTitle: a create on a WithLockedTitle context stores the
// title locked, on the plain and the project create, so the auto-titler is
// refused while a manual rename still replaces it; a create without it leaves
// the title open.
func TestCreateWithLockedTitle(t *testing.T) {
	t.Parallel()

	s := newTestStore(t)
	seedAccount(t, s, "u@x.com")
	ctx := context.Background()
	locked := WithLockedTitle(ctx)

	open, err := s.CreateConversation(ctx, "u@x.com", "open", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	plain, err := s.CreateConversation(locked, "u@x.com", "Morning sweep", "victoria", "", false)
	if err != nil {
		t.Fatalf("CreateConversation (locked): %v", err)
	}
	proj, err := s.CreateProject(ctx, &Project{OwnerEmail: "u@x.com", Name: "Growth"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	inProject, err := s.CreateProjectConversation(locked, "u@x.com", "Weekly pipeline", "victoria", "", false, proj.ID, nil)
	if err != nil {
		t.Fatalf("CreateProjectConversation (locked): %v", err)
	}
	openProject, err := s.CreateProjectConversation(ctx, "u@x.com", "open project chat", "victoria", "", false, proj.ID, nil)
	if err != nil {
		t.Fatalf("CreateProjectConversation: %v", err)
	}

	for _, c := range []*Conversation{plain, inProject} {
		if !c.TitleLocked {
			t.Errorf("%q: returned unlocked", c.Title)
		}
		if got, _ := s.Get(ctx, "u@x.com", c.ID); got == nil || !got.TitleLocked {
			t.Errorf("%q: stored unlocked: %+v", c.Title, got)
		}
		if err := s.UpdateTitle(ctx, "u@x.com", c.ID, "robot"); !errors.Is(err, ErrTitleLocked) {
			t.Errorf("%q: UpdateTitle want ErrTitleLocked, got %v", c.Title, err)
		}
		if err := s.RenameTitle(ctx, "u@x.com", c.ID, "by hand"); err != nil {
			t.Errorf("%q: RenameTitle: %v", c.Title, err)
		}
		if got, _ := s.Get(ctx, "u@x.com", c.ID); got.Title != "by hand" || !got.TitleLocked {
			t.Errorf("after rename: %+v", got)
		}
	}
	for _, c := range []*Conversation{open, openProject} {
		if c.TitleLocked {
			t.Errorf("%q: locked without WithLockedTitle", c.Title)
		}
		if err := s.UpdateTitle(ctx, "u@x.com", c.ID, "robot"); err != nil {
			t.Errorf("%q: UpdateTitle on an open title: %v", c.Title, err)
		}
	}
}
