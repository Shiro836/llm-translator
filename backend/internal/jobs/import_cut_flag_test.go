package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// fakeQualityWriter records the flags an import writes on the stored row.
type fakeQualityWriter struct {
	err   error
	calls int
	ids   []uuid.UUID
	flags [][]domain.QualityFlag
}

func (f *fakeQualityWriter) SetQualityFlags(_ context.Context, id uuid.UUID, flags []domain.QualityFlag) error {
	f.calls++
	f.ids = append(f.ids, id)
	f.flags = append(f.flags, flags)
	return f.err
}

// cutAligned is the aligner's answer for ch.101: placed, but its ending
// comparison reads the translation as cut.
const cutAligned = `[{"ru":101,"cn":101,"quality":"ok","cut":true,"note":"перевод обрывается на середине"}]`

// B-57: a cut verdict is evidence, never a veto. Live 2026-08-18 the
// batch-downloaded ch.101 (a complete subscription bundle) was refused as "cut
// by the auth wall — refresh your cookies". Now the chapter is STORED, the
// verdict rides along as the §3.14 `cut` flag, and the job succeeds; the
// ending comparison that decides `unfinished` lives in `check_quality` only.
func TestImportChapterStoresCutChapterFlagged(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 101,
		ordinal:    101,
		align:      true,
		originals:  []int{100, 101, 102},
		answers:    []string{cutAligned},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v — a cut verdict must not fail the import", err)
	}
	if len(h.chaps.got) != 1 {
		t.Fatalf("stored %d chapters, want the chapter", len(h.chaps.got))
	}
	if h.chaps.got[0].Ordinal != 101 {
		t.Fatalf("ordinal = %d, want 101", h.chaps.got[0].Ordinal)
	}
	if h.quality.calls != 1 {
		t.Fatalf("SetQualityFlags calls = %d, want 1", h.quality.calls)
	}
	flags := h.quality.flags[0]
	if len(flags) != 1 || flags[0].Flag != domain.QualityFlagCut {
		t.Fatalf("flags = %+v, want one %q flag", flags, domain.QualityFlagCut)
	}
	if !strings.Contains(flags[0].Detail, "обрывается") {
		t.Fatalf("detail = %q, want the aligner's note", flags[0].Detail)
	}
	// The flag goes on the row that was just stored.
	if h.quality.ids[0] == uuid.Nil {
		t.Error("the flag was written without a translated chapter id")
	}
	// …and the sibling quality check still learns where it landed (B-56).
	if len(h.retarget.calls) != 1 || h.retarget.calls[0].ordinal != 101 {
		t.Errorf("retarget calls = %+v, want one at ordinal 101", h.retarget.calls)
	}
}

// The chapter is stored first: a failed flag write is retryable, never a
// reason to throw the text away.
func TestImportChapterCutFlagWriteFailureIsTransient(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 101,
		ordinal:    101,
		align:      true,
		originals:  []int{100, 101, 102},
		answers:    []string{cutAligned},
	})
	h.quality.err = errors.New("connection reset")

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
}

// The site's login stub is the one piece of hard evidence: the session was not
// accepted, so nothing is stored and the message may name the cookies.
func TestImportChapterLoginStubIsPermanent(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 101,
		ordinal:    101,
		align:      true,
		originals:  []int{100, 101, 102},
		chapter:    &transfetcher.Chapter{Title: "Глава 101", Text: "Войдите, чтобы читать главу", AuthWallHint: true},
	})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if len(h.chaps.got) != 0 || h.quality.calls != 0 {
		t.Fatalf("stored %d chapters / %d verdicts for the login stub", len(h.chaps.got), h.quality.calls)
	}
	if h.llm.calls != 0 {
		t.Errorf("LLM called %d times for a page that is not a chapter", h.llm.calls)
	}
	if !strings.Contains(err.Error(), "cookie") {
		t.Errorf("the login stub is where the message may name the cookies, got: %v", err)
	}
}

// A clean import writes no verdict at all — an unflagged row stays unflagged.
func TestImportChapterCleanImportWritesNoFlags(t *testing.T) {
	h := newAlignHarness(t, alignOpts{
		siteNumber: 101,
		ordinal:    101,
		align:      true,
		originals:  []int{100, 101, 102},
		answers:    []string{`[{"ru":101,"cn":101,"quality":"ok","cut":false,"note":""}]`},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if h.quality.calls != 0 {
		t.Fatalf("SetQualityFlags calls = %d, want 0 for a clean import", h.quality.calls)
	}
}
