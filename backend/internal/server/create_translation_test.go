package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// fakeOriginalSvc serves one original.
type fakeOriginalSvc struct{ original *domain.Original }

func (f *fakeOriginalSvc) Create(context.Context, *domain.CreateOriginalParams) (*domain.Original, error) {
	panic("not used")
}
func (f *fakeOriginalSvc) GetByID(_ context.Context, id uuid.UUID) (*domain.Original, error) {
	if f.original != nil && f.original.ID == id {
		return f.original, nil
	}
	return nil, nil
}
func (f *fakeOriginalSvc) FindBySourceURL(context.Context, string) (*domain.Original, error) {
	return nil, nil
}
func (f *fakeOriginalSvc) Update(context.Context, uuid.UUID, *domain.CreateOriginalParams) (*domain.Original, error) {
	return nil, nil
}
func (f *fakeOriginalSvc) UpdateCoverURL(context.Context, uuid.UUID, string) error { return nil }
func (f *fakeOriginalSvc) List(context.Context) ([]*domain.Original, error)        { return nil, nil }
func (f *fakeOriginalSvc) Delete(context.Context, uuid.UUID) error                 { return nil }

// recordingBookSvc records what the handler asked the service to create and
// validates the same way the real service does (B-16/B-17: the fields the
// handler no longer guesses must reach the service unchanged).
type recordingBookSvc struct {
	*fakeBookSvc
	created *domain.CreateTranslatedBookParams
}

func (f *recordingBookSvc) Create(_ context.Context, p *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error) {
	f.created = p
	if p.TargetLang == "" {
		return nil, fmt.Errorf("%w: target_lang is required", domain.ErrValidation)
	}
	if !domain.ValidFlow(p.Flow) {
		return nil, fmt.Errorf("%w: unknown flow %q", domain.ErrValidation, p.Flow)
	}
	return &domain.TranslatedBook{ID: uuid.New(), Title: p.Title}, nil
}

func newCreateTranslationHarness(t *testing.T) (*chi.Mux, *domain.Original, *recordingBookSvc) {
	t.Helper()
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	original := &domain.Original{ID: uuid.New(), Title: "原书", SourceLang: "zh"}
	books := &recordingBookSvc{fakeBookSvc: &fakeBookSvc{}}
	h := &PageHandler{
		render:    renderer,
		originals: &fakeOriginalSvc{original: original},
		books:     books,
		ac: rbac.NewChecker(&fakePermStore{perms: []rbac.Permission{
			{Action: rbac.ActionWrite, ResourceType: rbac.ResTranslatedBook},
		}}, 0),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	router := chi.NewRouter()
	router.Post("/originals/{id}/translate", h.originalCreateTranslation)
	return router, original, books
}

func postForm(t *testing.T, router *chi.Mux, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// B-17: a missing target_lang is a 400, never a silent "ru".
func TestCreateTranslationRequiresTargetLang(t *testing.T) {
	router, original, books := newCreateTranslationHarness(t)
	epID := uuid.New()

	rec := postForm(t, router, "/originals/"+original.ID.String()+"/translate", url.Values{
		"title":             {"Книга"},
		"flow":              {domain.FlowAgent},
		"agent_endpoint_id": {epID.String()},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if books.created == nil {
		t.Fatal("the handler never called the service")
	}
	if books.created.TargetLang != "" {
		t.Fatalf("target_lang = %q — the handler still substitutes a default", books.created.TargetLang)
	}
}

// The happy path still passes every field through.
func TestCreateTranslationPassesFieldsThrough(t *testing.T) {
	router, original, books := newCreateTranslationHarness(t)
	epID := uuid.New()

	rec := postForm(t, router, "/originals/"+original.ID.String()+"/translate", url.Values{
		"title":             {"Книга"},
		"target_lang":       {"ru"},
		"flow":              {domain.FlowAgent},
		"agent_endpoint_id": {epID.String()},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: %s", rec.Code, rec.Body.String())
	}
	p := books.created
	if p == nil {
		t.Fatal("the handler never called the service")
	}
	if p.TargetLang != "ru" || p.Flow != domain.FlowAgent || p.OriginalID != original.ID {
		t.Fatalf("params = %+v", p)
	}
	if p.AgentEndpointID == nil || *p.AgentEndpointID != epID {
		t.Fatalf("agent endpoint = %v, want %v", p.AgentEndpointID, epID)
	}
}

// An unknown flow is refused before anything is created (B-14/B-16).
func TestCreateTranslationRejectsUnknownFlow(t *testing.T) {
	router, original, _ := newCreateTranslationHarness(t)

	rec := postForm(t, router, "/originals/"+original.ID.String()+"/translate", url.Values{
		"title":       {"Книга"},
		"target_lang": {"ru"},
		"flow":        {"nonsense"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
