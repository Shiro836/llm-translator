package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/dbtx"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
)

// ---------------------------------------------------------------------------
// §3.15 Publish as a unit — glossary drafts and staged updates.
//
// A run writes into the glossary through two staging areas keyed by its job id:
//   - glossary_entries.draft_job_id — entries it created;
//   - glossary_entry_updates_pending — patches to entries that were already
//     committed when the run started.
// Both are visible only to that job (GlossaryScope) and are either promoted in
// the same transaction as the chapter (PromoteDrafts) or deleted
// (DiscardDrafts). Nothing else in the system ever sees them.
// ---------------------------------------------------------------------------

// stagePendingUpdate records the run's update to a committed entry. A second
// update of the same entry in the same run replaces the patch — the run's own
// reads always show the latest, and the commit applies exactly one UPDATE.
func (r *GlossaryRepo) stagePendingUpdate(ctx context.Context, jobID uuid.UUID, e *domain.GlossaryEntry) error {
	patch := domain.GlossaryEntryPatch{
		TermTranslated: e.TermTranslated,
		Context:        e.Context,
		Singular:       e.Singular,
		Plural:         e.Plural,
		BaseUpdatedAt:  e.UpdatedAt,
	}
	if e.Embedding != nil {
		patch.Embedding = e.Embedding.Slice()
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("marshal pending patch: %w", err)
	}

	q := QB.
		Insert("glossary_entry_updates_pending").
		Columns("job_id", "entry_id", "patch").
		Values(jobID, e.ID, raw).
		Suffix("ON CONFLICT (job_id, entry_id) DO UPDATE SET patch = EXCLUDED.patch, created_at = now()")

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build stage pending update: %w", err)
	}
	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("stage pending update: %w", err)
	}
	return nil
}

// pendingPatches loads the patches a job staged, keyed by entry id.
func (r *GlossaryRepo) pendingPatches(ctx context.Context, jobID uuid.UUID) (map[uuid.UUID]domain.GlossaryEntryPatch, error) {
	q := QB.
		Select("entry_id", "patch").
		From("glossary_entry_updates_pending").
		Where("job_id = ?", jobID)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list pending updates: %w", err)
	}
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending updates: %w", err)
	}
	defer rows.Close()

	out := map[uuid.UUID]domain.GlossaryEntryPatch{}
	for rows.Next() {
		var id uuid.UUID
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var patch domain.GlossaryEntryPatch
		if err := json.Unmarshal(raw, &patch); err != nil {
			return nil, fmt.Errorf("decode pending patch of %s: %w", id, err)
		}
		out[id] = patch
	}
	return out, rows.Err()
}

// applyPatch overlays a staged patch onto a committed row so the run reads
// back what it wrote. updated_at is deliberately untouched: it is the guard
// value the commit re-checks.
func applyPatch(e *domain.GlossaryEntry, patch domain.GlossaryEntryPatch) {
	e.TermTranslated = patch.TermTranslated
	e.Singular = patch.Singular
	e.Plural = patch.Plural
	if patch.Context != nil {
		e.Context = patch.Context
	}
	if len(patch.Embedding) > 0 {
		v := pgvector.NewVector(patch.Embedding)
		e.Embedding = &v
	}
}

// overlayPending applies the scope's staged updates to a single entry.
func (r *GlossaryRepo) overlayPending(ctx context.Context, scope domain.GlossaryScope, e *domain.GlossaryEntry) error {
	if scope.DraftJobID == nil || e == nil || e.DraftJobID != nil {
		return nil
	}
	patches, err := r.pendingPatches(ctx, *scope.DraftJobID)
	if err != nil {
		return err
	}
	if patch, ok := patches[e.ID]; ok {
		applyPatch(e, patch)
	}
	return nil
}

// scanEntriesInScope scans rows and overlays the scope's staged updates.
func (r *GlossaryRepo) scanEntriesInScope(ctx context.Context, scope domain.GlossaryScope, sql string, args ...any) ([]domain.GlossaryEntry, error) {
	entries, err := r.scanEntries(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if scope.DraftJobID == nil || len(entries) == 0 {
		return entries, nil
	}
	patches, err := r.pendingPatches(ctx, *scope.DraftJobID)
	if err != nil {
		return nil, err
	}
	if len(patches) == 0 {
		return entries, nil
	}
	for i := range entries {
		if entries[i].DraftJobID != nil {
			continue
		}
		if patch, ok := patches[entries[i].ID]; ok {
			applyPatch(&entries[i], patch)
		}
	}
	return entries, nil
}

// findStagedTranslated finds an entry whose translation this run STAGED (the
// committed row still carries the old one), so the dedupe gate of
// propose_glossary_entry cannot miss a term the run itself renamed.
func (r *GlossaryRepo) findStagedTranslated(ctx context.Context, glossaryID uuid.UUID, term string, scope domain.GlossaryScope) (*domain.GlossaryEntry, error) {
	if scope.DraftJobID == nil {
		return nil, nil
	}
	patches, err := r.pendingPatches(ctx, *scope.DraftJobID)
	if err != nil {
		return nil, err
	}
	for id, patch := range patches {
		if !strEqualFold(patch.TermTranslated, term) {
			continue
		}
		e, err := r.GetEntryByIDInScope(ctx, id, scope)
		if err != nil {
			return nil, err
		}
		if e != nil && e.GlossaryID == glossaryID {
			return e, nil
		}
	}
	return nil, nil
}

// PromoteDrafts commits everything the job staged and reports the ids that
// have to be remapped in the chapter chunks being published (§3.15):
//
//   - a draft whose (glossary_id, term_original) is still free becomes a
//     committed entry (draft_job_id = NULL);
//   - a draft whose term was committed meanwhile by ANOTHER job (nobody can
//     see anybody's drafts, so both may have proposed it) loses: the committed
//     row is kept, the draft is deleted and its id is returned mapped to the
//     committed one, so the chapter's chunks reference the surviving entry.
//     Never a second entry, never a dropped chunk.
//   - each staged update is applied through the §3.11 guard SQL; a patch that
//     no longer applies (the entry was claimed by a user or changed) is dropped
//     with a warning — the chapter still publishes.
//
// It must run inside the caller's transaction, together with the chapter
// upsert: the chunks reference the entry ids it produces.
func (r *GlossaryRepo) PromoteDrafts(ctx context.Context, jobID uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	if _, ok := dbtx.FromContext(ctx); !ok {
		return nil, fmt.Errorf("PromoteDrafts must run inside a transaction (with the chapter upsert)")
	}

	drafts, err := r.listDrafts(ctx, jobID)
	if err != nil {
		return nil, err
	}

	remap := map[uuid.UUID]uuid.UUID{}
	promoted := 0
	for _, d := range drafts {
		committed, err := r.FindByOriginalTermInScope(ctx, d.GlossaryID, d.TermOriginal, domain.GlossaryScope{})
		if err != nil {
			return nil, fmt.Errorf("promote drafts: look up committed term: %w", err)
		}
		if committed != nil {
			remap[d.ID] = committed.ID
			if err := r.deleteEntryRow(ctx, d.ID); err != nil {
				return nil, err
			}
			slog.Info("glossary draft lost a race, chunk refs remapped",
				"job_id", jobID,
				"glossary_id", d.GlossaryID,
				"term_original", d.TermOriginal,
				"draft_entry_id", d.ID,
				"committed_entry_id", committed.ID,
				"draft_translation", d.TermTranslated,
				"committed_translation", committed.TermTranslated,
			)
			continue
		}
		if err := r.promoteDraftRow(ctx, d.ID); err != nil {
			return nil, err
		}
		promoted++
	}

	applied, dropped, err := r.applyPendingUpdates(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if _, err := r.deletePendingUpdates(ctx, jobID); err != nil {
		return nil, err
	}

	slog.Info("glossary drafts committed",
		"job_id", jobID,
		"promoted", promoted,
		"remapped", len(remap),
		"updates_applied", applied,
		"updates_dropped", dropped,
	)
	return remap, nil
}

// DiscardDrafts deletes everything a job staged. It runs on every failure path
// of a job that may have created entries, and defensively at the START of the
// job: a process that died mid-run cannot clean up after itself, and a retry
// carries the SAME job id, so its leftovers are removed before the new attempt
// stages anything. That is cleanup keyed by job id, not a fallback.
func (r *GlossaryRepo) DiscardDrafts(ctx context.Context, jobID uuid.UUID) (domain.DraftDiscardCounts, error) {
	var counts domain.DraftDiscardCounts

	pending, err := r.deletePendingUpdates(ctx, jobID)
	if err != nil {
		return counts, err
	}
	counts.PendingUpdates = pending

	q := QB.
		Delete("glossary_entries").
		Where("draft_job_id = ?", jobID)

	sql, args, err := q.ToSql()
	if err != nil {
		return counts, fmt.Errorf("build delete drafts: %w", err)
	}
	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return counts, fmt.Errorf("delete drafts: %w", err)
	}
	counts.Entries = int(tag.RowsAffected())
	return counts, nil
}

// CountDrafts reports how many draft entries a job currently holds (tests and
// diagnostics; the handlers use the counts returned by DiscardDrafts).
func (r *GlossaryRepo) CountDrafts(ctx context.Context, jobID uuid.UUID) (int, error) {
	q := QB.
		Select("count(*)").
		From("glossary_entries").
		Where("draft_job_id = ?", jobID)

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count drafts: %w", err)
	}
	var n int
	err = r.db.QueryRow(ctx, sql, args...).Scan(&n)
	return n, err
}

// CountPendingUpdates reports how many updates a job has staged.
func (r *GlossaryRepo) CountPendingUpdates(ctx context.Context, jobID uuid.UUID) (int, error) {
	q := QB.
		Select("count(*)").
		From("glossary_entry_updates_pending").
		Where("job_id = ?", jobID)

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count pending updates: %w", err)
	}
	var n int
	err = r.db.QueryRow(ctx, sql, args...).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func (r *GlossaryRepo) listDrafts(ctx context.Context, jobID uuid.UUID) ([]domain.GlossaryEntry, error) {
	q := QB.
		Select(entryCols...).
		From("glossary_entries").
		Where("draft_job_id = ?", jobID).
		OrderBy("created_at")

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list drafts: %w", err)
	}
	entries, err := r.scanEntries(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	return entries, nil
}

func (r *GlossaryRepo) promoteDraftRow(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Update("glossary_entries").
		Set("draft_job_id", nil).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build promote draft: %w", err)
	}
	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("promote draft %s: %w", id, err)
	}
	return nil
}

func (r *GlossaryRepo) deleteEntryRow(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Delete("glossary_entries").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build delete entry row: %w", err)
	}
	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("delete entry row %s: %w", id, err)
	}
	return nil
}

// applyPendingUpdates writes the staged patches through the guard SQL.
func (r *GlossaryRepo) applyPendingUpdates(ctx context.Context, jobID uuid.UUID) (applied, dropped int, err error) {
	patches, err := r.pendingPatches(ctx, jobID)
	if err != nil {
		return 0, 0, err
	}
	for id, patch := range patches {
		q := QB.
			Update("glossary_entries").
			Set("term_translated", patch.TermTranslated).
			Set("forms_sg", patch.Singular).
			Set("forms_pl", patch.Plural).
			Set("updated_at", sq.Expr("now()")).
			Where("id = ?", id).
			Where("auto_generated = true").
			Where("draft_job_id IS NULL").
			Where("updated_at = ?", patch.BaseUpdatedAt)

		if patch.Context != nil {
			q = q.Set("context", *patch.Context)
		}
		if len(patch.Embedding) > 0 {
			q = q.Set("embedding", pgvector.NewVector(patch.Embedding))
		}

		sql, args, buildErr := q.ToSql()
		if buildErr != nil {
			return applied, dropped, fmt.Errorf("build apply pending update: %w", buildErr)
		}
		tag, execErr := r.db.Exec(ctx, sql, args...)
		if execErr != nil {
			return applied, dropped, fmt.Errorf("apply pending update %s: %w", id, execErr)
		}
		if tag.RowsAffected() == 0 {
			// The entry was claimed by a user or changed since the run read it
			// — the guard (§3.11) wins, the chapter still publishes.
			dropped++
			slog.Warn("staged glossary update dropped at commit: entry changed or claimed",
				"job_id", jobID, "entry_id", id, "term_translated", patch.TermTranslated)
			continue
		}
		applied++
	}
	return applied, dropped, nil
}

func (r *GlossaryRepo) deletePendingUpdates(ctx context.Context, jobID uuid.UUID) (int, error) {
	q := QB.
		Delete("glossary_entry_updates_pending").
		Where("job_id = ?", jobID)

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build delete pending updates: %w", err)
	}
	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("delete pending updates: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// strEqualFold compares two terms the way FindByTranslatedTerm does in SQL
// (lower(a) = lower(b)).
func strEqualFold(a, b string) bool { return strings.EqualFold(a, b) }
