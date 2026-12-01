package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// checkQualityTimeout: the job does one small LLM call (the ending
// comparison) plus two deterministic passes over the text.
const checkQualityTimeout = 300

// addQualityCheck appends the check_quality sibling of a chapter job (§3.14).
// It depends on the job that produced the text and nothing depends on it, so
// the checks never sit on the critical path of a book's translation.
func addQualityCheck(b *queue.BatchBuilder, bookID, chapterID uuid.UUID, ordinal int, after *queue.Job) {
	j := b.Add("check_quality", fmt.Sprintf("Check ch.%d", ordinal), map[string]any{
		"translated_book_id": bookID,
		"chapter_id":         chapterID,
		"ordinal":            ordinal,
	}).WithTimeout(checkQualityTimeout)
	if after != nil {
		j.After(*after)
	}
}

// bookCheckQuality enqueues a maintenance batch: one check_quality job per
// chapter that already has a translation and whose ordinal is in the posted
// [from, to] range, with no dependencies at all — the checks are read-only,
// so they can all run at once. The range is required, like the translate
// start: an inverted or missing one is a 400, never "the whole book".
func (h *PageHandler) bookCheckQuality(w http.ResponseWriter, r *http.Request) {
	book, ok := h.qualityBookPrelude(w, r)
	if !ok {
		return
	}
	fromCh, _ := strconv.Atoi(r.FormValue("from"))
	toCh, _ := strconv.Atoi(r.FormValue("to"))
	if fromCh <= 0 {
		fromCh = 1
	}
	if toCh <= 0 || toCh < fromCh {
		http.Error(w, "invalid chapter range", http.StatusBadRequest)
		return
	}

	chapters, err := h.chapters.ListByBook(r.Context(), book.ID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("check quality: list translated chapters", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}

	// B-23: a chapter that another job is rewriting right now would be judged
	// on its old text — and that job brings its own chained check anyway.
	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), book.ID)
	if err != nil {
		h.logger.Error("check quality: list active jobs", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list active jobs", http.StatusInternalServerError)
		return
	}

	b := queue.NewBatch(fmt.Sprintf("Quality check: %s (ch.%d–%d)", book.Title, fromCh, toCh))
	for _, ch := range chapters {
		if ch.Ordinal < fromCh || ch.Ordinal > toCh {
			continue
		}
		if active[ch.Ordinal] {
			h.logger.Info("quality check skips busy ordinal", "book_id", book.ID, "ordinal", ch.Ordinal)
			continue
		}
		addQualityCheck(b, book.ID, ch.ChapterID, ch.Ordinal, nil)
	}

	h.finishQualityBatch(w, r, book, b)
}

// bookRetranslateFlagged re-translates exactly the chapters a quality check
// flagged, each with its own check afterwards. Same guards as the normal
// translate start: an agent endpoint, a flow, and never a second job for an
// ordinal that is already busy (B-11/B-23).
func (h *PageHandler) bookRetranslateFlagged(w http.ResponseWriter, r *http.Request) {
	book, ok := h.qualityBookPrelude(w, r)
	if !ok {
		return
	}
	if book.Flow == "" {
		http.Error(w, "no flow configured", http.StatusBadRequest)
		return
	}

	flagged, err := h.chapters.ListFlaggedByBook(r.Context(), book.ID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("retranslate flagged: list flagged chapters", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}

	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), book.ID)
	if err != nil {
		h.logger.Error("retranslate flagged: list active jobs", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list active jobs", http.StatusInternalServerError)
		return
	}

	// §3.21: the button carries no selectors today, so an empty choice means
	// the book's own endpoint and flow — but the same parser runs, so a form
	// that starts posting them is honoured (and a bad one is refused here).
	opts, err := h.parseTranslateOptions(r, book)
	if err != nil {
		h.logger.Error("retranslate flagged: bad model choice", "error", err, "book_id", book.ID)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	b := queue.NewBatch(fmt.Sprintf("Retranslate flagged: %s", book.Title))
	var prev *queue.Job
	for _, ch := range flagged {
		if active[ch.Ordinal] {
			h.logger.Info("retranslate flagged skips busy ordinal", "book_id", book.ID, "ordinal", ch.Ordinal)
			continue
		}
		j := b.Add("translate_chapter", fmt.Sprintf("Ch.%d", ch.Ordinal),
			translateJobPayload(book.ID, ch.ChapterID, ch.Ordinal, opts)).WithTimeout(600)
		if prev != nil {
			j.After(*prev)
		}
		addQualityCheck(b, book.ID, ch.ChapterID, ch.Ordinal, &j)
		prev = &j
	}

	h.finishQualityBatch(w, r, book, b)
}

// qualityBookPrelude resolves the book and refuses what cannot work: both
// batches need the book's agent endpoint (the cut check is an LLM call).
func (h *PageHandler) qualityBookPrelude(w http.ResponseWriter, r *http.Request) (*domain.TranslatedBook, bool) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, false
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return nil, false
	}

	book, err := h.books.GetByID(r.Context(), bookID)
	if err != nil {
		h.logger.Error("get translated book", "error", err, "book_id", bookID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return nil, false
	}
	if book.AgentEndpointID == nil {
		http.Error(w, "no agent endpoint configured", http.StatusBadRequest)
		return nil, false
	}
	return book, true
}

// finishQualityBatch enqueues the batch, or redirects back when there is
// nothing to do — the same contract as the other book-page batch starts.
func (h *PageHandler) finishQualityBatch(w http.ResponseWriter, r *http.Request, book *domain.TranslatedBook, b *queue.BatchBuilder) {
	params := b.Params()
	if len(params.Jobs) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/books/%s", book.ID), http.StatusSeeOther)
		return
	}
	if _, _, err := h.jobsSvc.EnqueueBatch(r.Context(), params); err != nil {
		h.logger.Error("enqueue quality batch", "error", err, "book_id", book.ID, "batch", params.Name)
		http.Error(w, "failed to create jobs", http.StatusInternalServerError)
		return
	}
	w.Header().Set("HX-Trigger", "translation-started")
	w.WriteHeader(http.StatusOK)
}
