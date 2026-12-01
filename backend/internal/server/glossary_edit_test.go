package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// §3.18: the entry form is a `number` radio plus a 2×6 grid of case inputs
// (sg_nom…pl_pre). Every number round-trips, and a violation is an error the
// handler renders — the parse never repairs the input.
func decl(nominative string) domain.Declension {
	d := make(domain.Declension, domain.CaseCount)
	d[domain.CaseNom] = nominative
	for i := 1; i < domain.CaseCount; i++ {
		d[i] = nominative + "-" + domain.CaseLabels[i]
	}
	return d
}

func entryFormPost(number string, sg, pl domain.Declension, extra map[string]string) *http.Request {
	form := url.Values{}
	form.Set("term_original", "林峰")
	form.Set("term_translated", "Линь Фэн")
	form.Set("category", "character")
	form.Set("number", number)
	for i, name := range domain.CaseNames {
		if i < len(sg) {
			form.Set("sg_"+name, sg[i])
		}
		if i < len(pl) {
			form.Set("pl_"+name, pl[i])
		}
	}
	for k, v := range extra {
		form.Set(k, v)
	}
	r := httptest.NewRequest(http.MethodPost, "/books/b/glossary/entries", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestParseEntryForm_Numbers(t *testing.T) {
	sg := decl("Линь Фэн")
	pl := decl("Линь Фэны")

	cases := []struct {
		name    string
		number  string
		sg, pl  domain.Declension
		extra   map[string]string
		wantNum domain.Number
	}{
		{name: "singular only", number: "sg", sg: sg, wantNum: domain.NumberSg},
		{name: "singular and plural", number: "sg_pl", sg: sg, pl: pl, wantNum: domain.NumberSgPl},
		{
			name: "plural only", number: "pl", pl: decl("Небесные Врата"),
			extra: map[string]string{"term_translated": "Небесные Врата"}, wantNum: domain.NumberPl,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vals, err := parseEntryForm(entryFormPost(c.number, c.sg, c.pl, c.extra))
			if err != nil {
				t.Fatalf("parseEntryForm: %v", err)
			}
			if got := domain.NumberOf(vals.Singular, vals.Plural); got != c.wantNum {
				t.Fatalf("number = %q, want %q", got, c.wantNum)
			}
			if err := domain.ValidateForms(vals.Singular, vals.Plural, vals.TermTranslated); err != nil {
				t.Errorf("parsed values do not satisfy the invariant: %v", err)
			}
		})
	}

	// The block a number excludes is not read, even when the browser posts it
	// (the inputs stay in the DOM).
	vals, err := parseEntryForm(entryFormPost("sg", sg, pl, nil))
	if err != nil {
		t.Fatalf("parseEntryForm: %v", err)
	}
	if len(vals.Plural) != 0 {
		t.Errorf("number=sg kept a plural: %v", vals.Plural)
	}
}

func TestParseEntryForm_Rejects(t *testing.T) {
	sg := decl("Линь Фэн")
	missing := decl("Линь Фэн")
	missing[domain.CaseAcc] = ""

	cases := []struct {
		name   string
		number string
		sg, pl domain.Declension
		extra  map[string]string
		want   string
	}{
		{name: "no number", number: "", sg: sg, want: "number must be one of"},
		{name: "empty case", number: "sg", sg: missing, want: "acc is empty"},
		{name: "nominative mismatch", number: "sg", sg: decl("Линь Фэна"), want: "must equal singular.nom"},
		{name: "no declension", number: "sg", sg: domain.Declension{"", "", "", "", "", ""}, want: "nom is empty"},
		{name: "sg_pl without plural", number: "sg_pl", sg: sg, pl: domain.Declension{"", "", "", "", "", ""}, want: "plural"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vals, err := parseEntryForm(entryFormPost(c.number, c.sg, c.pl, c.extra))
			if err == nil {
				t.Fatalf("accepted an invalid form: %+v", vals)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %q, want it to name %q", err, c.want)
			}
		})
	}
}

// The category <select> is built from the domain constants; an unknown value
// from a hand-crafted POST must be rejected (no fallback to "other").
func TestParseCategory(t *testing.T) {
	got, err := parseCategory("character")
	if err != nil || got == nil || *got != domain.CategoryCharacter {
		t.Fatalf("parseCategory(character) = %v, %v", got, err)
	}
	if got, err := parseCategory(""); err != nil || got != nil {
		t.Fatalf(`parseCategory("") = %v, %v; want nil, nil`, got, err)
	}
	if _, err := parseCategory("wizard"); err == nil {
		t.Fatalf("parseCategory(wizard) accepted an unknown category")
	}
}

func TestGlossaryCategories(t *testing.T) {
	cats := glossaryCategories()
	if len(cats) != 8 {
		t.Fatalf("glossaryCategories() = %v, want all 8 domain categories", cats)
	}
	seen := map[domain.GlossaryCategory]bool{}
	for _, c := range cats {
		if seen[c] {
			t.Fatalf("duplicate category %q", c)
		}
		seen[c] = true
		if _, err := parseCategory(string(c)); err != nil {
			t.Errorf("category %q offered by the form is rejected on parse: %v", c, err)
		}
	}
}

// The card and form partials must parse and carry the ids/fields the HTMX
// wiring depends on (target id, optimistic-concurrency token, auto badge).
func TestGlossaryPartialsRender(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}

	cat := domain.CategoryCharacter
	ctxText := "protagonist"
	entry := &domain.GlossaryEntry{
		ID:             uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		GlossaryID:     uuid.New(),
		TermOriginal:   "林峰",
		TermTranslated: "Линь Фэн",
		Category:       &cat,
		Context:        &ctxText,
		Singular:       decl("Линь Фэн"),
		Plural:         decl("Линь Фэны"),
		AutoGenerated:  true,
		UpdatedAt:      time.Date(2026, 8, 17, 12, 0, 0, 123456789, time.UTC),
	}
	view := newGlossaryEntryView("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", entry, true)

	card := renderPartialString(t, renderer, "glossary_entry", view)
	for _, want := range []string{
		`id="entry-11111111-2222-3333-4444-555555555555"`,
		`hx-target="#entry-11111111-2222-3333-4444-555555555555"`,
		"/books/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/glossary/entries/11111111-2222-3333-4444-555555555555/edit",
		"/delete",
		">auto<",
		// §3.18: the card lists the forms with their case labels.
		"И Линь Фэн · Р Линь Фэн-Р",
		"мн.",
		"И Линь Фэны · Р Линь Фэны-Р",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card partial missing %q:\n%s", want, card)
		}
	}

	// Read-only viewers get no edit/delete controls.
	readOnly := renderPartialString(t, renderer, "glossary_entry", newGlossaryEntryView("b", entry, false))
	if strings.Contains(readOnly, "/edit") || strings.Contains(readOnly, "/delete") {
		t.Errorf("card partial exposes write controls without permission:\n%s", readOnly)
	}

	form := renderPartialString(t, renderer, "glossary_entry_form", view)
	for _, want := range []string{
		`name="updated_at" value="2026-08-17T12:00:00.123456789Z"`,
		`name="term_translated"`,
		`value="character" selected`,
		// §3.18: the number radio (sg+pl checked here) and the 2×6 case grid.
		`name="number" value="sg_pl" checked`,
		`name="sg_nom" class="dialog-input dialog-input--full" value="Линь Фэн"`,
		`name="sg_pre" class="dialog-input dialog-input--full" value="Линь Фэн-П"`,
		`name="pl_nom" class="dialog-input dialog-input--full" value="Линь Фэны"`,
		`name="pl_pre" class="dialog-input dialog-input--full" value="Линь Фэны-П"`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("form partial missing %q:\n%s", want, form)
		}
	}

	notice := renderPartialString(t, renderer, "glossary_notice", map[string]any{"Message": "already exists"})
	if !strings.Contains(notice, "already exists") {
		t.Errorf("notice partial: %s", notice)
	}
}

func renderPartialString(t *testing.T, r *Renderer, name string, data any) string {
	t.Helper()
	rec := httptest.NewRecorder()
	r.RenderPartial(rec, name, data)
	if rec.Code != http.StatusOK {
		t.Fatalf("render %s: status %d (%s)", name, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// B-21: a book with no attached glossary renders the page with no Pagination
// value at all — template execution dies at `partials/pagination` and the body
// is truncated (the empty state never reaches the browser).
func TestGlossaryPageWithoutGlossaryRenders(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/books/b/glossary", nil)
	renderer.RenderPage(rec, req, "glossary", emptyGlossaryPageData("b", "Book", BackLink{URL: "/books/b", Label: "Book"}))

	body := rec.Body.String()
	if !strings.Contains(body, "No entries") {
		t.Fatalf("empty state missing — render stopped early:\n%s", body)
	}
}

// A rejected save renders the form again with the error AND the values the
// editor typed — the write never reaches the repo (parseEntryForm fails before
// it), so nothing is stored.
func TestGlossaryEntryFormRendersValidationError(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	cat := domain.CategoryCharacter
	entry := &domain.GlossaryEntry{
		ID: uuid.New(), GlossaryID: uuid.New(), TermOriginal: "林峰",
		TermTranslated: "Линь Фэн", Category: &cat, Singular: decl("Линь Фэн"),
		UpdatedAt: time.Now(),
	}
	view := newGlossaryEntryView("b", entry, true)

	typed := decl("Линь Фэн")
	typed[domain.CaseAcc] = "" // the cell the editor left blank
	r := entryFormPost("sg_pl", typed, decl("Линь Фэны"), nil)
	if _, err := parseEntryForm(r); err == nil {
		t.Fatal("the invalid form was accepted")
	} else {
		view.Error = err.Error()
	}
	applySubmittedForms(&view, r)

	out := renderPartialString(t, renderer, "glossary_entry_form", view)
	if !strings.Contains(out, "acc is empty") {
		t.Errorf("form does not show the validation error:\n%s", out)
	}
	if !strings.Contains(out, `name="number" value="sg_pl" checked`) {
		t.Errorf("form lost the submitted number:\n%s", out)
	}
	if !strings.Contains(out, `name="pl_nom" class="dialog-input dialog-input--full" value="Линь Фэны"`) {
		t.Errorf("form lost the submitted plural forms:\n%s", out)
	}
}

// The "Add entry" form on the glossary page renders the same declension grid,
// blank.
func TestGlossaryPageAddFormHasDeclensionGrid(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	data := emptyGlossaryPageData("b", "Book", BackLink{URL: "/books/b", Label: "Book"})
	data["CanEdit"] = true

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/books/b/glossary", nil)
	renderer.RenderPage(rec, req, "glossary", data)

	body := rec.Body.String()
	for _, want := range []string{`name="number" value="sg" checked`, `name="sg_nom"`, `name="pl_pre"`} {
		if !strings.Contains(body, want) {
			t.Errorf("add form missing %q:\n%s", want, body)
		}
	}
}
