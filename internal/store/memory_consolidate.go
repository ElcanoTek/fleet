package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ElcanoTek/fleet/internal/pgtext"
)

// MemoryConsolidationSnapshotHash hashes the reviewed state of a memory
// (content, kind, and validity window) for consolidation preview/apply. If a
// user edits the text, kind, or validity window (e.g. extending valid_to on an
// expired memory) between preview and apply, the snapshot hash changes and the
// stale action is skipped.
func MemoryConsolidationSnapshotHash(m *Memory) string {
	var vf, vt string
	if m.ValidFrom != nil {
		vf = fmt.Sprintf("%d", *m.ValidFrom)
	}
	if m.ValidTo != nil {
		vt = fmt.Sprintf("%d", *m.ValidTo)
	}
	sum := sha256.Sum256([]byte(m.Content + "\x00" + m.Kind + "\x00" + vf + "\x00" + vt))
	return hex.EncodeToString(sum[:])
}

// The three things a memory clean-up can do.
const (
	ConsolidateRetire = "retire"
	ConsolidateMerge  = "merge"
	ConsolidatePin    = "pin"
)

// MemoryConsolidationAction is one change the user chose from a clean-up
// preview.
type MemoryConsolidationAction struct {
	Type string
	// IDs is the one memory to retire or pin, or the two or more to merge.
	IDs []string
	// Hashes is MemoryContentHash of each memory as the user reviewed it.
	Hashes map[string]string
	// MergedContent and MergedKind are the memory a merge creates.
	MergedContent string
	MergedKind    string
}

// MemoryConsolidationResult counts actions, not memories: a merge of three
// counts once in Merged.
type MemoryConsolidationResult struct {
	Retired int `json:"retired"`
	Merged  int `json:"merged"`
	Pinned  int `json:"pinned"`
	Skipped int `json:"skipped"`
}

// ApplyMemoryConsolidation applies the user's chosen actions in one
// transaction. An action is skipped, whole, when a memory it names is not a
// saved, unretired personal memory of the user's, was edited since the
// review, was already used by an earlier action, or (retire and merge) is
// pinned; the others still apply. Nothing is deleted: a merge retires its
// sources with retired_by naming the memory that replaced them.
func (s *Store) ApplyMemoryConsolidation(ctx context.Context, userEmail string, actions []MemoryConsolidationAction) (MemoryConsolidationResult, error) {
	var ids []string
	for _, a := range actions {
		ids = append(ids, a.IDs...)
	}
	email := normalizeEmail(userEmail)
	var res MemoryConsolidationResult
	err := s.withAccountRow(ctx, email, func(tx *sql.Tx) error {
		available, err := lockActiveMemoriesTx(ctx, tx, email, ids)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		for _, a := range actions {
			targets := consolidationTargets(a, available)
			if targets == nil {
				res.Skipped++
				continue
			}
			if err := applyConsolidationTx(ctx, tx, email, a, targets, now); err != nil {
				return err
			}
			for _, m := range targets {
				delete(available, m.ID)
			}
			switch a.Type {
			case ConsolidateRetire:
				res.Retired++
			case ConsolidateMerge:
				res.Merged++
			case ConsolidatePin:
				res.Pinned++
			}
		}
		return nil
	})
	if err != nil {
		return MemoryConsolidationResult{}, err
	}
	return res, nil
}

// lockActiveMemoriesTx locks and returns the saved, unretired personal
// memories among ids, by id.
func lockActiveMemoriesTx(ctx context.Context, tx *sql.Tx, email string, ids []string) (map[string]*Memory, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+memoryColumns+` FROM chat.memories
		 WHERE id = ANY($1::text[]) AND user_email = $2 AND project_id IS NULL
		   AND source <> 'proposed' AND retired_at IS NULL
		 ORDER BY id FOR UPDATE`, ids, email)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Memory{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out[m.ID] = m
	}
	return out, rows.Err()
}

// consolidationTargets returns the memories a names, or nil when the action
// must be skipped.
func consolidationTargets(a MemoryConsolidationAction, available map[string]*Memory) []*Memory {
	ids := slices.Compact(slices.Sorted(slices.Values(a.IDs)))
	switch a.Type {
	case ConsolidateRetire, ConsolidatePin:
		if len(ids) != 1 {
			return nil
		}
	case ConsolidateMerge:
		trimmed := strings.TrimSpace(pgtext.Content(a.MergedContent))
		if len(ids) < 2 || trimmed == "" || utf8.RuneCountInString(trimmed) > maxMemoryContentRunes {
			return nil
		}
	default:
		return nil
	}
	targets := make([]*Memory, 0, len(ids))
	for _, id := range ids {
		m := available[id]
		// A pinned memory is the user's to change by hand, and pinning one
		// again would report a change that did not happen.
		if m == nil || m.Pinned || a.Hashes[id] != MemoryConsolidationSnapshotHash(m) {
			return nil
		}
		// One memory has one validity window, so memories with different ones
		// cannot become one without making a dated fact look timeless.
		if len(targets) > 0 && !targets[0].SameValidity(m) {
			return nil
		}
		targets = append(targets, m)
	}
	return targets
}

// applyConsolidationTx writes one action whose targets passed
// consolidationTargets and are locked.
func applyConsolidationTx(ctx context.Context, tx *sql.Tx, email string, a MemoryConsolidationAction, targets []*Memory, now int64) error {
	if a.Type == ConsolidatePin {
		_, err := tx.ExecContext(ctx,
			`UPDATE chat.memories SET pinned = TRUE, updated_at = $1 WHERE id = $2 AND user_email = $3`,
			now, targets[0].ID, email)
		return err
	}
	var replacedBy *string
	if a.Type == ConsolidateMerge {
		id := uuid.NewString()
		// source and origin "manual": the user approved this text in the
		// memory manager, and it came from no one chat. It is allowed in team
		// chats only when every source was, in the same team: the merged text
		// holds something of each.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO chat.memories (id, user_email, content, source, kind, origin, valid_from, valid_to, learned_at, created_at, updated_at, team_chats_team_id)
			 VALUES ($1, $2, $3, 'manual', $4, 'manual', $5, $6, $7, $7, $7, $8)`,
			id, email, normalizeMemoryContent(a.MergedContent), NormalizeMemoryKind(a.MergedKind),
			targets[0].ValidFrom, targets[0].ValidTo, now, commonTeamID(targets)); err != nil {
			return err
		}
		replacedBy = &id
	}
	ids := make([]string, len(targets))
	for i, m := range targets {
		ids[i] = m.ID
	}
	_, err := tx.ExecContext(ctx,
		`UPDATE chat.memories SET retired_at = $1, retired_by = $2, updated_at = $1
		 WHERE id = ANY($3::text[]) AND user_email = $4`,
		now, replacedBy, ids, email)
	return err
}
