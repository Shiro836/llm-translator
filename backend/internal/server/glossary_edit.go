package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
)

// Human glossary CRUD (PLANS §3.5) — inline HTMX editing of glossary entries.
// Every write claims the entry for the user (auto_generated=false) and is
// guarded optimistically on updated_at (B-6); deletes are refused while
// published chapters reference the entry (B-12).

// glossaryEntryView is the single shape rendered by the card and the form
// partials — both on the list page and on every HTMX response — so a saved
// entry looks exactly like a listed one.
type glossaryEntryView struct {
	BookID     string
	Entry      *domain.GlossaryEntry
	CanEdit    bool
	Categories []domain.GlossaryCategory
	UpdatedAt  string // RFC3339Nano; the optimistic-concurrency token
	// §3.18: the form is a number radio plus a 2×6 grid of case inputs. The
	// view carries the six labelled cells of each number so the template does
	// no index arithmetic.
	Number   domain.Number
	Singular []caseCell
	Plural   []caseCell
	Error    string // rendered inline on 400/409 responses
	Stale    bool   // true when the row changed under the editor
}

// caseCell is one input of the declension grid: the form field name
// ("sg_gen"), the Russian label shown next to it, and the current value.
type caseCell struct {
	Field string
	Name  string
	Label string
	Value string
}

// caseCells builds the six inputs of one number; a nil declension yields six
// empty inputs (the number the entry does not have).
func caseCells(prefix string, d domain.Declension) []caseCell {
	cells := make([]caseCell, domain.CaseCount)
	for i, name := range domain.CaseNames {
		value := ""
		if i < len(d) {
			value = d[i]
		}
		cells[i] = caseCell{
			Field: prefix + "_" + name,
			Name:  name,
			Label: domain.CaseLabels[i],
			Value: value,
		}
	}
	return cells
}

func newGlossaryEntryView(bookID string, e *domain.GlossaryEntry, canEdit bool) glossaryEntryView {
	number := e.Number()
	if number == "" {
		// A row that predates §3.18 or a rejected draft: the form opens on the
		// singular-only shape so the editor can fill it in. Nothing is stored
		// until it validates.
		number = domain.NumberSg
	}
	return glossaryEntryView{
		BookID:     bookID,
		Entry:      e,
		CanEdit:    canEdit,
		Categories: glossaryCategories(),
		UpdatedAt:  e.UpdatedAt.Format(time.RFC3339Nano),
		Number:     number,
		Singular:   caseCells("sg", e.Singular),
		Plural:     caseCells("pl", e.Plural),
	}
}

// emptyEntryFormCells is the blank 2×6 grid the "Add entry" form on the
// glossary page renders.
func emptyEntryFormCells() map[string]any {
	return map[string]any{
		"Number":   domain.NumberSg,
		"Singular": caseCells("sg", nil),
		"Plural":   caseCells("pl", nil),
	}
}

// emptyGlossaryPageData is the glossary page data for a book with nothing
// attached: no entries to list and no glossary to write to. Pagination must
// still be present — the page renders `partials/pagination`, which dies on a
// missing value and truncates the body (B-21).
func emptyGlossaryPageData(bookID, bookTitle string, back BackLink) map[string]any {
	return map[string]any{
		"NavPath":    "/",
		"BackLink":   back,
		"BookID":     bookID,
		"BookTitle":  bookTitle,
		"Entries":    nil,
		"Total":      0,
		"CanEdit":    false,
		"Categories": glossaryCategories(),
		"NewEntry":   emptyEntryFormCells(),
		"Pagination": newPagination("/books/"+bookID+"/glossary", 1, 0, "", "#glossary-results", true),
	}
}

// glossaryCategories lists the categories the <select> offers, in domain order.
func glossaryCategories() []domain.GlossaryCategory {
	return []domain.GlossaryCategory{
		domain.CategoryCharacter,
		domain.CategoryPlace,
		domain.CategoryTechnique,
		domain.CategoryItem,
		domain.CategoryRank,
		domain.CategoryOrganization,
		domain.CategoryCreature,
		domain.CategoryOther,
	}
}

// parseCategory maps a form value to a category. Empty means "no category";
// anything unknown is an error — no fallback to "other".
func parseCategory(v string) (*domain.GlossaryCategory, error) {
	if v == "" {
		return nil, nil
	}
	for _, c := range glossaryCategories() {
		if string(c) == v {
			cat := c
			return &cat, nil
		}
	}
	return nil, fmt.Errorf("unknown category %q", v)
}

// parseDeclensionFields reads one number's six case inputs ("sg_nom"…"sg_pre").
// Every cell is taken as typed (trimmed); nothing is dropped or reordered —
// domain.ValidateForms decides whether the set is acceptable.
func parseDeclensionFields(r *http.Request, prefix string) domain.Declension {
	d := make(domain.Declension, domain.CaseCount)
	for i, name := range domain.CaseNames {
		d[i] = strings.TrimSpace(r.FormValue(prefix + "_" + name))
	}
	return d
}

// entryFormValues holds the editable fields of an entry as submitted.
type entryFormValues struct {
	TermOriginal   string
	TermTranslated string
	Category       *domain.GlossaryCategory
	Context        *string
	Number         domain.Number
	Singular       domain.Declension
	Plural         domain.Declension
}

func parseEntryForm(r *http.Request) (*entryFormValues, error) {
	if err := r.ParseForm(); err != nil {
		return nil, fmt.Errorf("bad form: %w", err)
	}
	v := &entryFormValues{
		TermOriginal:   strings.TrimSpace(r.FormValue("term_original")),
		TermTranslated: strings.TrimSpace(r.FormValue("term_translated")),
	}
	if v.TermTranslated == "" {
		return nil, errors.New("translation is required")
	}
	cat, err := parseCategory(strings.TrimSpace(r.FormValue("category")))
	if err != nil {
		return nil, err
	}
	v.Category = cat
	if c := strings.TrimSpace(r.FormValue("context")); c != "" {
		v.Context = &c
	}

	// §3.18: the radio says which numbers the entry has; only those blocks are
	// read, and the whole set must satisfy the same invariant the agent tools
	// and the storage CHECKs enforce. No silent fix-ups.
	v.Number = domain.Number(strings.TrimSpace(r.FormValue("number")))
	switch v.Number {
	case domain.NumberSg:
		v.Singular = parseDeclensionFields(r, "sg")
	case domain.NumberSgPl:
		v.Singular = parseDeclensionFields(r, "sg")
		v.Plural = parseDeclensionFields(r, "pl")
	case domain.NumberPl:
		v.Plural = parseDeclensionFields(r, "pl")
	default:
		return nil, fmt.Errorf("number must be one of %q, %q, %q", domain.NumberSg, domain.NumberSgPl, domain.NumberPl)
	}
	if err := domain.ValidateForms(v.Singular, v.Plural, v.TermTranslated); err != nil {
		return nil, err
	}
	return v, nil
}

// applySubmittedForms overlays the submitted number and case cells onto a
// view so a rejected save comes back with the editor's own input.
func applySubmittedForms(view *glossaryEntryView, r *http.Request) {
	if n := domain.Number(strings.TrimSpace(r.FormValue("number"))); n != "" {
		view.Number = n
	}
	view.Singular = caseCells("sg", parseDeclensionFields(r, "sg"))
	view.Plural = caseCells("pl", parseDeclensionFields(r, "pl"))
}

// embedTerm embeds "<original> <translated>" for semantic search. The embedder
// is optional at runtime (CLAUDE.md); when it is missing or fails, nil is
// returned and the stored vector is left untouched rather than wiped.
func (h *PageHandler) embedTerm(original, translated string) *pgvector.Vector {
	if h.embedFn == nil {
		return nil
	}
	vec, err := h.embedFn(original + " " + translated)
	if err != nil {
		h.logger.Error("glossary entry: embed term", "term", original, "error", err)
		return nil
	}
	return &vec
}

// loadBookEntry resolves {id} + {entryID} and verifies the entry lives in a
// glossary attached to that book. It writes the response on failure.
func (h *PageHandler) loadBookEntry(w http.ResponseWriter, r *http.Request) (uuid.UUID, *domain.GlossaryEntry, bool) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return uuid.Nil, nil, false
	}
	entryID, err := uuid.Parse(chi.URLParam(r, "entryID"))
	if err != nil {
		http.Error(w, "invalid entry id", http.StatusBadRequest)
		return uuid.Nil, nil, false
	}

	entry, err := h.glossaries.GetEntryByID(r.Context(), entryID)
	if err != nil {
		h.logger.Error("glossary entry: load", "entry", entryID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return uuid.Nil, nil, false
	}
	if entry == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return uuid.Nil, nil, false
	}

	glossaries, err := h.glossaries.ListByBookAttachment(r.Context(), bookID)
	if err != nil {
		h.logger.Error("glossary entry: list book glossaries", "book", bookID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return uuid.Nil, nil, false
	}
	for _, g := range glossaries {
		if g.ID == entry.GlossaryID {
			return bookID, entry, true
		}
	}
	http.Error(w, "not found", http.StatusNotFound)
	return uuid.Nil, nil, false
}

// canEditGlossary reports whether the caller may write glossary entries; the
// same permission that starts a translation (agents write the same rows).
func (h *PageHandler) canEditGlossary(r *http.Request) bool {
	return h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil)
}

// renderPartialStatus renders a partial with a non-200 status (HTMX swaps it
// in thanks to the beforeSwap hook on the glossary page).
func (h *PageHandler) renderPartialStatus(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	h.render.RenderPartial(w, name, data)
}

// GET /books/{id}/glossary/entries/{entryID} — the card (used by Cancel).
func (h *PageHandler) glossaryEntryCard(w http.ResponseWriter, r *http.Request) {
	bookID, entry, ok := h.loadBookEntry(w, r)
	if !ok {
		return
	}
	h.render.RenderPartial(w, "glossary_entry", newGlossaryEntryView(bookID.String(), entry, h.canEditGlossary(r)))
}

// GET /books/{id}/glossary/entries/{entryID}/edit — the inline edit form.
func (h *PageHandler) glossaryEntryEditForm(w http.ResponseWriter, r *http.Request) {
	if !h.canEditGlossary(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	bookID, entry, ok := h.loadBookEntry(w, r)
	if !ok {
		return
	}
	h.render.RenderPartial(w, "glossary_entry_form", newGlossaryEntryView(bookID.String(), entry, true))
}

// POST /books/{id}/glossary/entries/{entryID} — save a human edit.
func (h *PageHandler) glossaryEntrySave(w http.ResponseWriter, r *http.Request) {
	if !h.canEditGlossary(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	bookID, entry, ok := h.loadBookEntry(w, r)
	if !ok {
		return
	}

	view := newGlossaryEntryView(bookID.String(), entry, true)

	vals, err := parseEntryForm(r)
	if err != nil {
		// Re-render with what the editor typed, not with the stored row: a
		// 2×6 grid is too much work to lose over one rejected cell.
		view.Error = err.Error()
		applySubmittedForms(&view, r)
		h.renderPartialStatus(w, http.StatusBadRequest, "glossary_entry_form", view)
		return
	}
	// The form carries the updated_at it was rendered with — the optimistic
	// guard (B-6). No value means the client did not go through the form.
	seen, err := time.Parse(time.RFC3339Nano, r.FormValue("updated_at"))
	if err != nil {
		view.Error = "missing or malformed updated_at"
		h.renderPartialStatus(w, http.StatusBadRequest, "glossary_entry_form", view)
		return
	}

	upd := *entry
	upd.TermTranslated = vals.TermTranslated
	upd.Category = vals.Category
	upd.Context = vals.Context
	upd.Singular = vals.Singular
	upd.Plural = vals.Plural
	upd.UpdatedAt = seen
	upd.Embedding = h.embedTerm(entry.TermOriginal, vals.TermTranslated)

	err = h.glossaries.UpdateEntryByUser(r.Context(), &upd)
	if errors.Is(err, domain.ErrConflict) {
		h.logger.Warn("glossary entry: stale save", "entry", entry.ID, "seen", seen)
		view.Error = "This entry was modified by someone else — reload to see the current version."
		view.Stale = true
		h.renderPartialStatus(w, http.StatusConflict, "glossary_entry_form", view)
		return
	}
	if err != nil {
		h.logger.Error("glossary entry: save", "entry", entry.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	fresh, err := h.glossaries.GetEntryByID(r.Context(), entry.ID)
	if err != nil || fresh == nil {
		h.logger.Error("glossary entry: reload after save", "entry", entry.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.render.RenderPartial(w, "glossary_entry", newGlossaryEntryView(bookID.String(), fresh, true))
}

// POST /books/{id}/glossary/entries/{entryID}/delete — B-12 guarded delete.
func (h *PageHandler) glossaryEntryDelete(w http.ResponseWriter, r *http.Request) {
	if !h.canEditGlossary(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	bookID, entry, ok := h.loadBookEntry(w, r)
	if !ok {
		return
	}

	err := h.glossaries.DeleteEntry(r.Context(), entry.ID)
	if errors.Is(err, domain.ErrReferenced) {
		h.logger.Warn("glossary entry: delete refused", "entry", entry.ID, "error", err)
		view := newGlossaryEntryView(bookID.String(), entry, true)
		view.Error = strings.TrimPrefix(err.Error(), "referenced: ") +
			" — published chapters keep their text, but the link would dangle. Re-render those chapters first."
		h.renderPartialStatus(w, http.StatusConflict, "glossary_entry", view)
		return
	}
	if err != nil {
		h.logger.Error("glossary entry: delete", "entry", entry.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Empty body + outerHTML swap removes the card.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
}

// POST /books/{id}/glossary/entries — create an entry in the book's auto glossary.
func (h *PageHandler) glossaryEntryCreate(w http.ResponseWriter, r *http.Request) {
	if !h.canEditGlossary(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	glossaries, err := h.glossaries.ListByBookAttachment(r.Context(), bookID)
	if err != nil {
		h.logger.Error("glossary entry: list book glossaries", "book", bookID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// The auto glossary is the book's own write target (B-4/B-10). No auto
	// glossary → the book predates that guarantee; fail loudly, no fallback to
	// some other attached (possibly shared) glossary.
	var target *domain.Glossary
	for i := range glossaries {
		if glossaries[i].IsAuto {
			target = &glossaries[i]
			break
		}
	}
	if target == nil {
		h.logger.Error("glossary entry: book has no auto glossary", "book", bookID)
		h.renderNotice(w, http.StatusBadRequest, "This book has no auto glossary attached — nothing to write to.")
		return
	}

	vals, err := parseEntryForm(r)
	if err != nil {
		h.renderNotice(w, http.StatusBadRequest, err.Error())
		return
	}
	if vals.TermOriginal == "" {
		h.renderNotice(w, http.StatusBadRequest, "The original term is required.")
		return
	}

	if existing, err := h.glossaries.FindByOriginalTerm(r.Context(), target.ID, vals.TermOriginal); err != nil {
		h.logger.Error("glossary entry: find by term", "term", vals.TermOriginal, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if existing != nil {
		h.renderNotice(w, http.StatusConflict, fmt.Sprintf("%q is already in the glossary (→ %s). Edit that entry instead.", vals.TermOriginal, existing.TermTranslated))
		return
	}

	created, err := h.glossaries.CreateEntry(r.Context(), &domain.CreateGlossaryEntryParams{
		GlossaryID:     target.ID,
		TermOriginal:   vals.TermOriginal,
		TermTranslated: vals.TermTranslated,
		Category:       vals.Category,
		Context:        vals.Context,
		Singular:       vals.Singular,
		Plural:         vals.Plural,
		Embedding:      h.embedTerm(vals.TermOriginal, vals.TermTranslated),
		AutoGenerated:  false,
	})
	if err != nil {
		h.logger.Error("glossary entry: create", "glossary", target.ID, "term", vals.TermOriginal, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// CreateEntry is ON CONFLICT DO NOTHING + SELECT: a row that came back
	// auto-generated or with a different translation existed already (an agent
	// won the race between the check above and the insert) — report the clash
	// instead of claiming a create (B-5, same rule as the agent tool).
	if created.AutoGenerated || created.TermTranslated != vals.TermTranslated {
		h.renderNotice(w, http.StatusConflict, fmt.Sprintf("%q was created concurrently (→ %s). Reload and edit that entry.", vals.TermOriginal, created.TermTranslated))
		return
	}

	h.render.RenderPartial(w, "glossary_entry", newGlossaryEntryView(bookID.String(), created, true))
}

// renderNotice answers a create/validation failure with a dismissible banner
// that HTMX prepends to the entry list.
func (h *PageHandler) renderNotice(w http.ResponseWriter, status int, msg string) {
	h.renderPartialStatus(w, status, "glossary_notice", map[string]any{"Message": msg})
}
