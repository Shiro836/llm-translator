package translator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// §3.15 "Publish as a unit". A run stages every glossary write under its job
// id (drafts + pending updates). Exactly one of two things happens to that
// staging area:
//
//   - commitGlossary — inside the transaction that upserts the chapter, so the
//     chunks and the entries they reference land together;
//   - discardDrafts — on every path that does not publish (agent failure,
//     transport error, cancellation, nudge exhaustion, a refactor that changed
//     nothing), and defensively at the start of the job.
//
// The cleanup is keyed by job id and idempotent, which is what makes the
// start-of-job call safe: a process killed mid-run cannot clean up after
// itself, and a retry carries the same job id.

// draftCleanupTimeout bounds the cleanup query on the failure path, where the
// job context is usually already cancelled.
const draftCleanupTimeout = 30 * time.Second

// requireJobContext checks the invariants every §3.15 publish path depends on:
// a job id to key the staging area with, and a transaction runner to commit
// the chapter and the glossary together. Both are wiring, so a missing one is
// permanent.
func requireJobContext(d Deps, job *domain.Job) error {
	if job.ID == uuid.Nil {
		return &domain.PermanentError{Err: fmt.Errorf("job has no id: glossary drafts cannot be scoped to it (§3.15)")}
	}
	if d.Tx == nil {
		return &domain.PermanentError{Err: fmt.Errorf("translator Deps.Tx is not wired: the chapter and its glossary drafts must commit in one transaction (§3.15)")}
	}
	return nil
}

// discardDrafts deletes the job's drafts and staged updates. It runs on a
// context detached from the job's (a cancelled job must still clean up) and
// never fails the caller: the leftovers are invisible to everyone and the next
// attempt of the same job id removes them.
func discardDrafts(ctx context.Context, d Deps, jobID uuid.UUID, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), draftCleanupTimeout)
	defer cancel()

	counts, err := d.Glossaries.DiscardDrafts(ctx, jobID)
	if err != nil {
		slog.Error("discard glossary drafts", "job_id", jobID, "reason", reason, "error", err)
		return
	}
	if counts.Empty() {
		return
	}
	slog.Info("glossary drafts discarded",
		"job_id", jobID,
		"reason", reason,
		"entries", counts.Entries,
		"pending_updates", counts.PendingUpdates,
	)
}

// commitGlossary promotes the job's drafts and applies its staged updates
// inside the caller's transaction, and hands the caller the chunks to write:
// a draft that lost a race against another job is replaced by the committed
// entry and the chunk references are remapped onto it (§3.15).
func commitGlossary(ctx context.Context, d Deps, jobID uuid.UUID, chunksJSON json.RawMessage) (json.RawMessage, error) {
	remap, err := d.Glossaries.PromoteDrafts(ctx, jobID)
	if err != nil {
		return nil, fmt.Errorf("promote glossary drafts: %w", err)
	}
	if len(remap) == 0 || len(chunksJSON) == 0 {
		return chunksJSON, nil
	}
	remapped, n, err := remapChunkRefs(chunksJSON, remap)
	if err != nil {
		return nil, err
	}
	slog.Info("chapter chunks remapped onto committed glossary entries",
		"job_id", jobID, "chunks_remapped", n, "entries", len(remap))
	return remapped, nil
}

// remapChunkRefs rewrites glossary_entry_id in the chunks JSON. The chunk text
// (the published snapshot) is never touched — only the reference moves, so no
// chunk is ever dropped.
func remapChunkRefs(raw json.RawMessage, remap map[uuid.UUID]uuid.UUID) (json.RawMessage, int, error) {
	var cs []domain.Chunk
	if err := json.Unmarshal(raw, &cs); err != nil {
		return nil, 0, fmt.Errorf("parse published chunks for remap: %w", err)
	}
	n := 0
	for i := range cs {
		if cs[i].GlossaryEntryID == nil {
			continue
		}
		id, err := uuid.Parse(*cs[i].GlossaryEntryID)
		if err != nil {
			// The executor only ever writes ids it produced; a broken one is a
			// bug, not something to paper over.
			return nil, 0, fmt.Errorf("published chunk carries an invalid glossary entry id %q", *cs[i].GlossaryEntryID)
		}
		target, ok := remap[id]
		if !ok {
			continue
		}
		s := target.String()
		cs[i].GlossaryEntryID = &s
		n++
	}
	out, err := json.Marshal(cs)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal remapped chunks: %w", err)
	}
	return out, n, nil
}
