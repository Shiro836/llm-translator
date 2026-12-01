package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/importer"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// maxImportUpload caps the multipart body of an import (§3.6). A book of a few
// thousand plain-text chapters stays far below this.
const maxImportUpload = 64 << 20 // 64 MiB

// importPreviewData is what partials/import_preview renders: the plan, or an
// error explaining why the upload cannot be imported, or the result summary.
type importPreviewData struct {
	BookID  string
	Plan    *ImportPlan
	Error   string
	Result  *importResult
	Refused bool
}

type importResult struct {
	Imported int
	Skipped  int
}

// importInput is the validated form of an import request. Both the preview and
// the commit endpoint take exactly the same fields — the commit button
// re-submits the same form.
type importInput struct {
	Mode             string // "zip" | "text"
	SplitRegex       *regexp.Regexp
	FirstLineIsTitle bool
	Offset           int
	Overwrite        bool
	SkipMissing      bool
}

// bookImportPreview parses the upload and shows how it would align with the
// book's original chapters. It writes nothing.
func (h *PageHandler) bookImportPreview(w http.ResponseWriter, r *http.Request) {
	h.handleImport(w, r, false)
}

// bookImport re-parses and re-plans the same upload and stores the chapters.
func (h *PageHandler) bookImport(w http.ResponseWriter, r *http.Request) {
	h.handleImport(w, r, true)
}

func (h *PageHandler) handleImport(w http.ResponseWriter, r *http.Request, commit bool) {
	ctx := r.Context()
	if !h.ac.Can(ctx, rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(ctx, bookID)
	if err != nil {
		h.logger.Error("get translated book", "error", err, "book_id", bookID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxImportUpload)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		h.logger.Error("parse import upload", "error", err, "book_id", bookID)
		h.renderImportError(w, bookID.String(), fmt.Sprintf("Upload rejected: %v (max %d MiB).", err, maxImportUpload>>20))
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			if err := r.MultipartForm.RemoveAll(); err != nil {
				h.logger.Error("clean up import upload", "error", err, "book_id", bookID)
			}
		}
	}()

	in, err := parseImportInput(r)
	if err != nil {
		h.renderImportError(w, bookID.String(), err.Error())
		return
	}

	chapters, err := h.parseImportFile(r, in)
	if err != nil {
		h.renderImportError(w, bookID.String(), err.Error())
		return
	}

	originalChapters, err := h.originalChapters.ListByOriginal(ctx, book.OriginalID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list original chapters", "error", err, "original_id", book.OriginalID)
		http.Error(w, "failed to list original chapters", http.StatusInternalServerError)
		return
	}
	originals := make(map[int]*domain.OriginalChapter, len(originalChapters))
	for _, ch := range originalChapters {
		originals[ch.Ordinal] = ch
	}

	translated, err := h.chapters.ListByBook(ctx, bookID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list translated chapters", "error", err, "book_id", bookID)
		http.Error(w, "failed to list translated chapters", http.StatusInternalServerError)
		return
	}
	existing := make(map[int]bool, len(translated))
	for _, ch := range translated {
		existing[ch.Ordinal] = true
	}

	plan := planImport(chapters, in.Offset, originals, existing, in.Overwrite, in.SkipMissing)

	if !commit {
		h.render.RenderPartial(w, "import_preview", importPreviewData{
			BookID:  bookID.String(),
			Plan:    &plan,
			Refused: plan.Refused(),
		})
		return
	}

	// Refuse the whole import while chapters have no original to attach to:
	// storing "most of" an upload leaves a book nobody can reason about.
	if plan.Refused() {
		w.WriteHeader(http.StatusBadRequest)
		h.render.RenderPartial(w, "import_preview", importPreviewData{
			BookID:  bookID.String(),
			Plan:    &plan,
			Refused: true,
			Error: fmt.Sprintf("%d chapter(s) have no original chapter at their target ordinal. "+
				"Fix the offset, fetch the missing originals, or tick “Skip chapters without an original”.", plan.NoOriginalCount),
		})
		return
	}

	rows := plan.Importable()
	if len(rows) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		h.render.RenderPartial(w, "import_preview", importPreviewData{
			BookID: bookID.String(),
			Plan:   &plan,
			Error:  "Nothing to import: every chapter of the upload is already translated. Tick “Overwrite existing translations” to replace them.",
		})
		return
	}

	importFlow := domain.ChapterFlowImport
	params := make([]*domain.CreateTranslatedChapterParams, 0, len(rows))
	for _, row := range rows {
		chunksJSON, err := json.Marshal([]domain.Chunk{{Text: row.Text}})
		if err != nil {
			h.logger.Error("marshal imported chunks", "error", err, "book_id", bookID, "ordinal", row.Ordinal)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		p := &domain.CreateTranslatedChapterParams{
			TranslatedBookID: bookID,
			ChapterID:        row.ChapterID,
			Ordinal:          row.Ordinal,
			TranslatedChunks: chunksJSON,
			Source:           domain.ChapterSourceImport,
			// §3.21: a human translation has no model behind it — the flow is
			// the whole provenance, endpoint and model stay NULL.
			TranslatedByFlow: &importFlow,
		}
		if row.Title != "" {
			title := row.Title
			p.TranslatedTitle = &title
		}
		params = append(params, p)
	}

	ordinals := make([]int, 0, len(params))
	for _, p := range params {
		ordinals = append(ordinals, p.Ordinal)
	}

	if _, err := h.chapters.ImportChapters(ctx, params); err != nil {
		h.logger.Error("import chapters", "error", err, "book_id", bookID, "count", len(params))
		w.WriteHeader(http.StatusInternalServerError)
		h.render.RenderPartial(w, "import_preview", importPreviewData{
			BookID: bookID.String(),
			Error:  fmt.Sprintf("Import failed, nothing was stored: %v", err),
		})
		return
	}

	// B-26: announce the import so every other open book/reader page refreshes
	// instead of waiting for its 30s poll (the site import job publishes the
	// same event per chapter).
	if err := h.bus.Publish(events.TopicJobs, events.Event{
		Type:  "import.done",
		Scope: map[string]string{"translated_book_id": bookID.String()},
		Data: map[string]any{
			"ordinals": ordinals,
			"count":    len(ordinals),
			"source":   domain.ChapterSourceImport,
		},
	}); err != nil {
		h.logger.Error("publish import event", "error", err, "book_id", bookID, "count", len(ordinals))
	}

	w.Header().Set("HX-Trigger", "translation-started")
	h.render.RenderPartial(w, "import_preview", importPreviewData{
		BookID: bookID.String(),
		Result: &importResult{
			Imported: len(params),
			Skipped:  plan.Total - len(params),
		},
	})
}

// parseImportInput validates the form fields shared by preview and commit.
func parseImportInput(r *http.Request) (importInput, error) {
	in := importInput{
		Mode:             r.FormValue("mode"),
		FirstLineIsTitle: r.FormValue("first_line_is_title") != "",
		Overwrite:        r.FormValue("overwrite") != "",
		SkipMissing:      r.FormValue("skip_missing") != "",
	}

	switch in.Mode {
	case "zip":
	case "text":
		expr := strings.TrimSpace(r.FormValue("split_regex"))
		if expr == "" {
			return in, fmt.Errorf("a chapter-heading regex is required when importing one big text file")
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return in, fmt.Errorf("invalid chapter-heading regex: %v", err)
		}
		in.SplitRegex = re
	default:
		return in, fmt.Errorf("unknown import mode %q (expected zip or text)", in.Mode)
	}

	// The form always sends an offset; 0 is a real value, not a fallback.
	if raw := strings.TrimSpace(r.FormValue("offset")); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil {
			return in, fmt.Errorf("offset must be a whole number, got %q", raw)
		}
		in.Offset = offset
	}

	return in, nil
}

// parseImportFile turns the uploaded file into chapters.
func (h *PageHandler) parseImportFile(r *http.Request, in importInput) ([]importer.Chapter, error) {
	file, header, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("choose a file to import: %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			h.logger.Error("close import upload", "error", err)
		}
	}()

	opts := importer.Options{FirstLineIsTitle: in.FirstLineIsTitle}
	if in.Mode == "zip" {
		chapters, err := importer.ParseZip(file, header.Size, opts)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", header.Filename, err)
		}
		return chapters, nil
	}

	chapters, err := importer.ParseSingleText(file, in.SplitRegex, opts)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", header.Filename, err)
	}
	return chapters, nil
}

// renderImportError answers a bad upload with the partial (400 so the dialog's
// beforeSwap hook shows it instead of htmx dropping the body).
func (h *PageHandler) renderImportError(w http.ResponseWriter, bookID, msg string) {
	w.WriteHeader(http.StatusBadRequest)
	h.render.RenderPartial(w, "import_preview", importPreviewData{BookID: bookID, Error: msg})
}

// StatusLabel / StatusClass drive the preview table's colour coding.
func (r ImportRow) StatusLabel() string {
	switch r.Status {
	case ImportStatusOK:
		return "import"
	case ImportStatusOverwrite:
		return "overwrite"
	case ImportStatusExists:
		return "already translated"
	case ImportStatusNoOriginal:
		return "no original chapter"
	case ImportStatusSkipped:
		return "skipped (no original)"
	}
	return string(r.Status)
}

func (r ImportRow) StatusClass() string {
	switch r.Status {
	case ImportStatusOK:
		return "import-status--ok"
	case ImportStatusOverwrite:
		return "import-status--overwrite"
	case ImportStatusExists, ImportStatusSkipped:
		return "import-status--skip"
	case ImportStatusNoOriginal:
		return "import-status--blocked"
	}
	return ""
}
