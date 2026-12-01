package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// bookPopulateGlossary enqueues a populate_glossary batch: one job per already
// translated chapter in the requested range.
// A glossary population never rewrites the translation, so it gets no
// quality check (§3.14): there would be nothing new to judge and every job
// would pay for an LLM call.
func (h *PageHandler) bookPopulateGlossary(w http.ResponseWriter, r *http.Request) {
	h.startExistingChapterBatch(w, r, "populate_glossary", "Glossary", nil, false)
}

// bookRefactor enqueues a refactor_chapter batch. Instructions are required —
// a refactor without them has nothing to do (the job would fail permanently).
func (h *PageHandler) bookRefactor(w http.ResponseWriter, r *http.Request) {
	instructions := strings.TrimSpace(r.FormValue("instructions"))
	if instructions == "" {
		http.Error(w, "instructions are required", http.StatusBadRequest)
		return
	}
	// A refactor replaces the published text → check it afterwards (§3.14).
	h.startExistingChapterBatch(w, r, "refactor_chapter", "Refactor", map[string]any{
		"instructions": instructions,
	}, true)
}

// startExistingChapterBatch is the shared enqueue path for the modes that
// operate on chapters which already have a translation (populate_glossary,
// refactor_chapter). Jobs are chained so one book is processed sequentially.
func (h *PageHandler) startExistingChapterBatch(
	w http.ResponseWriter,
	r *http.Request,
	jobType string,
	label string,
	extraPayload map[string]any,
	withQualityCheck bool,
) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(r.Context(), bookID)
	if err != nil {
		h.logger.Error("get translated book", "error", err, "book_id", bookID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if book.AgentEndpointID == nil {
		http.Error(w, "no agent endpoint configured", http.StatusBadRequest)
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

	// Eligible = chapters that already HAVE a translation (opposite of translate).
	translatedChapters, err := h.chapters.ListByBook(r.Context(), bookID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list translated chapters", "error", err, "book_id", bookID)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}

	// B-23: one active chapter-scoped job per ordinal, whatever its type — a
	// refactor must not run next to a translate/populate/import of the same
	// chapter, they all touch the same translated chapter and glossary.
	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), bookID)
	if err != nil {
		h.logger.Error("list active jobs", "error", err, "job_type", jobType, "book_id", bookID)
		http.Error(w, "failed to list active jobs", http.StatusInternalServerError)
		return
	}

	b := queue.NewBatch(fmt.Sprintf("%s: %s ch.%d-%d", label, book.Title, fromCh, toCh))
	var prev *queue.Job
	for _, ch := range planExisting(translatedChapters, active, fromCh, toCh) {
		payload := map[string]any{
			"translated_book_id": book.ID,
			"chapter_id":         ch.ChapterID,
			"ordinal":            ch.Ordinal,
		}
		for k, v := range extraPayload {
			payload[k] = v
		}
		j := b.Add(jobType, fmt.Sprintf("%s ch.%d", label, ch.Ordinal), payload).WithTimeout(600)
		if prev != nil {
			j.After(*prev)
		}
		if withQualityCheck {
			addQualityCheck(b, book.ID, ch.ChapterID, ch.Ordinal, &j)
		}
		prev = &j
	}

	params := b.Params()
	if len(params.Jobs) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/books/%s", bookID), http.StatusSeeOther)
		return
	}

	if _, _, err := h.jobsSvc.EnqueueBatch(r.Context(), params); err != nil {
		h.logger.Error("enqueue batch", "error", err, "job_type", jobType, "book_id", bookID)
		http.Error(w, "failed to create jobs", http.StatusInternalServerError)
		return
	}

	w.Header().Set("HX-Trigger", "translation-started")
	w.WriteHeader(http.StatusOK)
}
