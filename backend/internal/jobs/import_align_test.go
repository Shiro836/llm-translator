package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// fakeSeqLLM answers a queued list of responses (the import makes at most one
// call: the alignment, and only when it is on).
type fakeSeqLLM struct {
	answers []string
	err     error
	calls   int
	reqs    []*llmclient.Request
}

func (f *fakeSeqLLM) Complete(_ context.Context, req *llmclient.Request) (*llmclient.Response, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	if f.calls > len(f.answers) {
		return nil, fmt.Errorf("fakeSeqLLM: unexpected call %d", f.calls)
	}
	return &llmclient.Response{Text: f.answers[f.calls-1]}, nil
}

// fakeOrdinalOriginals serves the book's original chapters by id and by
// ordinal — the alignment window the job builds around the expected ordinal.
type fakeOrdinalOriginals struct {
	byOrdinal map[int]*domain.OriginalChapter
	ordinals  []int // ordinals asked for, in order
}

func newOrdinalOriginals(ordinals ...int) *fakeOrdinalOriginals {
	f := &fakeOrdinalOriginals{byOrdinal: map[int]*domain.OriginalChapter{}}
	for _, o := range ordinals {
		title := fmt.Sprintf("第%d章", o)
		f.byOrdinal[o] = &domain.OriginalChapter{
			ID:      uuid.New(),
			Ordinal: o,
			Title:   &title,
			RawText: fmt.Sprintf("第%d章的开头。他终于离开了。", o),
		}
	}
	return f
}

func (f *fakeOrdinalOriginals) GetByID(_ context.Context, id uuid.UUID) (*domain.OriginalChapter, error) {
	for _, ch := range f.byOrdinal {
		if ch.ID == id {
			return ch, nil
		}
	}
	return nil, nil
}

func (f *fakeOrdinalOriginals) GetByOrdinal(_ context.Context, _ uuid.UUID, ordinal int) (*domain.OriginalChapter, error) {
	f.ordinals = append(f.ordinals, ordinal)
	return f.byOrdinal[ordinal], nil
}

type alignOpts struct {
	siteNumber int
	ordinal    int
	align      bool
	answers    []string
	chapter    *transfetcher.Chapter
	fetchErr   error
	originals  []int
}

type alignHarness struct {
	jobID     uuid.UUID
	retarget  *fakeRetargeter
	chaps     *fakeImporter
	llm       *fakeSeqLLM
	quality   *fakeQualityWriter
	originals *fakeOrdinalOriginals
	site      *fakeTransSite
	run       func() error
}

func newAlignHarness(t *testing.T, o alignOpts) *alignHarness {
	t.Helper()

	chapter := o.chapter
	if chapter == nil {
		chapter = okChapter()
	}
	site := &fakeTransSite{chapter: chapter, err: o.fetchErr}
	registry := transfetcher.NewRegistry()
	registry.Register(site)

	originals := newOrdinalOriginals(o.originals...)
	endpointID := uuid.New()
	bookID := uuid.New()
	originalID := uuid.New()

	h := &alignHarness{
		retarget:  &fakeRetargeter{},
		chaps:     &fakeImporter{},
		llm:       &fakeSeqLLM{answers: o.answers},
		quality:   &fakeQualityWriter{},
		originals: originals,
		site:      site,
	}

	expected := originals.byOrdinal[o.ordinal]
	chapterID := uuid.New()
	if expected != nil {
		chapterID = expected.ID
	}

	payload, err := json.Marshal(ImportChapterPayload{
		TranslatedBookID: bookID,
		ChapterID:        chapterID,
		Ordinal:          o.ordinal,
		SiteNumber:       o.siteNumber,
		URL:              fmt.Sprintf("https://ifreedom.su/book/glava-%d-x/", o.siteNumber),
		SiteID:           "ifreedom",
		Align:            o.align,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	job := &domain.Job{ID: uuid.New(), JobType: "import_chapter", Payload: payload}
	h.jobID = job.ID

	handler := ImportChapterHandler(ImportChapterDeps{
		Sites:      registry,
		Dependents: h.retarget,
		Cookies:    SiteCookies{"ifreedom": "session=abc"},
		Chapters:   h.chaps,
		Quality:    h.quality,
		Originals:  originals,
		Books: &fakeBooks{book: &domain.TranslatedBook{
			ID: bookID, OriginalID: originalID, AgentEndpointID: &endpointID,
		}},
		Endpoints: &fakeEndpoints{ep: &domain.LLMEndpoint{ID: endpointID, MaxOutputTokens: 2048}},
		NewLLM:    func(*domain.LLMEndpoint) (llmclient.Client, error) { return h.llm, nil },
		Bus:       &fakeBus{},
	})
	h.run = func() error { return handler(context.Background(), job) }
	return h
}

// B-53: the ±3 alignment moved out of the preview and into the job. The
// aligner's answer overrides the number-based guess, and the chapter is stored
// at the ordinal it picked, attached to that original chapter.
func TestImportChapterAlignsInJob(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		align:      true,
		originals:  []int{4, 5, 6, 7, 8, 9, 10},
		answers:    []string{`[{"ru":7,"cn":8,"quality":"ok","cut":false,"note":""}]`},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if h.llm.calls != 1 {
		t.Fatalf("LLM calls = %d, want one alignment call", h.llm.calls)
	}
	if len(h.chaps.got) != 1 {
		t.Fatalf("stored %d chapters, want 1", len(h.chaps.got))
	}
	got := h.chaps.got[0]
	if got.Ordinal != 8 {
		t.Fatalf("ordinal = %d, want the aligner's 8", got.Ordinal)
	}
	if got.ChapterID != h.originals.byOrdinal[8].ID {
		t.Fatalf("chapter_id = %v, want the original chapter at ordinal 8 (%v)",
			got.ChapterID, h.originals.byOrdinal[8].ID)
	}
	// The candidate window is ±3 around the expected ordinal (§3.9).
	for _, want := range []int{4, 5, 6, 7, 8, 9, 10} {
		found := false
		for _, asked := range h.originals.ordinals {
			if asked == want {
				found = true
			}
		}
		if !found {
			t.Errorf("ordinal %d was not offered to the aligner (asked: %v)", want, h.originals.ordinals)
		}
	}
	// B-46: the endpoint's limit, never a constant.
	if h.llm.reqs[0].MaxOutputTokens != 2048 {
		t.Errorf("MaxOutputTokens = %d, want the endpoint's 2048", h.llm.reqs[0].MaxOutputTokens)
	}
}

// A chapter the aligner cannot place is not imported at a guessed ordinal:
// the job fails permanently and says why.
func TestImportChapterUnalignedIsPermanent(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		align:      true,
		originals:  []int{5, 6, 7, 8, 9},
		answers:    []string{`[{"ru":7,"cn":null,"quality":"suspicious","cut":false,"note":"нет соответствия"}]`},
	})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if len(h.chaps.got) != 0 {
		t.Fatalf("stored %d chapters although the aligner placed none", len(h.chaps.got))
	}
	if !strings.Contains(err.Error(), "align") {
		t.Errorf("error does not say alignment failed: %v", err)
	}
}

// Alignment off → no alignment call, and the payload's ordinal stands. B-57:
// this is every batch-mode import (§3.17) — zero LLM calls.
func TestImportChapterWithoutAlignDoesNotCallAligner(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		originals:  []int{7},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if h.llm.calls != 0 {
		t.Fatalf("LLM called %d times with alignment off", h.llm.calls)
	}
	if len(h.chaps.got) != 1 || h.chaps.got[0].Ordinal != 7 {
		t.Fatalf("stored %+v, want ch.7 as the payload says", h.chaps.got)
	}
}

// An answer that names an ordinal outside the window it was offered is not a
// mapping the job may act on: nothing is stored.
func TestImportChapterAlignAnswerOutsideWindowIsRefused(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		align:      true,
		originals:  []int{6, 7, 8},
		answers:    []string{`[{"ru":7,"cn":99,"quality":"ok","cut":false,"note":""}]`},
	})

	if err := h.run(); err == nil {
		t.Fatal("an out-of-window answer was accepted")
	}
	if len(h.chaps.got) != 0 {
		t.Error("stored a chapter at an ordinal the aligner was never offered")
	}
}

// B-55: the "reading too fast" CAPTCHA stub is a temporary refusal — retry it,
// never store it.
func TestImportChapterRateLimitStubIsTransient(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		originals:  []int{7},
		fetchErr:   fmt.Errorf("fetch https://ifreedom.su/book/glava-7-x/: %w", transfetcher.ErrRateLimited),
	})

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
	if !strings.Contains(err.Error(), "too fast") && !strings.Contains(err.Error(), "captcha") {
		t.Errorf("error does not explain the stub: %v", err)
	}
	if len(h.chaps.got) != 0 {
		t.Error("stored the captcha stub as a chapter")
	}
}

// Alignment needs the site's own chapter number — without it the job cannot
// build the aligner's item, and must say so instead of guessing.
func TestImportChapterAlignWithoutSiteNumberIsPermanent(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		ordinal:   7,
		align:     true,
		originals: []int{7},
	})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
}

// fakeRetargeter records how the import re-points its quality-check sibling.
type fakeRetargeter struct {
	calls []retargetCall
	err   error
}

type retargetCall struct {
	jobID     uuid.UUID
	jobType   string
	chapterID uuid.UUID
	ordinal   int
}

func (f *fakeRetargeter) RetargetChapterDependents(_ context.Context, jobID uuid.UUID, jobType string, chapterID uuid.UUID, ordinal int) (int, error) {
	f.calls = append(f.calls, retargetCall{jobID: jobID, jobType: jobType, chapterID: chapterID, ordinal: ordinal})
	if f.err != nil {
		return 0, f.err
	}
	return len(f.calls), nil
}

// B-56: the check_quality sibling was built from the ordinal the preview
// guessed. When the aligner moves the chapter, the import must re-point that
// sibling at what it actually stored — otherwise the check runs on an ordinal
// nobody imported and fails permanently.
func TestImportChapterRetargetsQualityCheckAfterShift(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		align:      true,
		originals:  []int{4, 5, 6, 7, 8, 9, 10},
		answers:    []string{`[{"ru":7,"cn":8,"quality":"ok","cut":false,"note":""}]`},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(h.retarget.calls) != 1 {
		t.Fatalf("retarget calls = %d, want 1", len(h.retarget.calls))
	}
	got := h.retarget.calls[0]
	if got.jobID != h.jobID {
		t.Errorf("retargeted the dependents of %v, want this job (%v)", got.jobID, h.jobID)
	}
	if got.jobType != "check_quality" {
		t.Errorf("retargeted job type = %q, want check_quality", got.jobType)
	}
	if got.ordinal != 8 {
		t.Errorf("retargeted ordinal = %d, want the stored 8", got.ordinal)
	}
	if got.chapterID != h.originals.byOrdinal[8].ID {
		t.Errorf("retargeted chapter_id = %v, want the original chapter at ordinal 8", got.chapterID)
	}
}

// It happens for every import, shift or not — the sibling then simply gets
// what it already had, and no branch has to guess whether it moved.
func TestImportChapterRetargetsQualityCheckWithoutShift(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		originals:  []int{7},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(h.retarget.calls) != 1 {
		t.Fatalf("retarget calls = %d, want 1", len(h.retarget.calls))
	}
	if h.retarget.calls[0].ordinal != 7 {
		t.Errorf("retargeted ordinal = %d, want 7", h.retarget.calls[0].ordinal)
	}
}

// The chapter is stored by then, so a failed re-point is retryable, not a
// silently unchecked chapter.
func TestImportChapterRetargetFailureIsTransient(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 7,
		ordinal:    7,
		originals:  []int{7},
	})
	h.retarget.err = errors.New("connection reset")

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
}
