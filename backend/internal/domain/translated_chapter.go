package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type TranslatedChapter struct {
	ID               uuid.UUID       `json:"id"`
	TranslatedBookID uuid.UUID       `json:"translated_book_id"`
	ChapterID        uuid.UUID       `json:"chapter_id"`
	Ordinal          int             `json:"ordinal"`
	TranslatedTitle  *string         `json:"translated_title,omitempty"`
	TranslatedChunks json.RawMessage `json:"translated_chunks"`
	TranslatedAt     time.Time       `json:"translated_at"`
	// Source is the provenance of the translation (§3.6).
	Source string `json:"source"`
	// QualityFlags is what the post-translation check found (§3.14). Never
	// nil-checked as "unknown": an empty array means "checked, nothing wrong"
	// only together with QualityCheckedAt.
	QualityFlags []QualityFlag `json:"quality_flags"`
	// QualityCheckedAt is nil until a check_quality job has run for this row.
	QualityCheckedAt *time.Time `json:"quality_checked_at,omitempty"`
	// §3.21 provenance of the WRITE that produced the text currently stored:
	// which endpoint row wrote it, the model that endpoint pointed at AT THAT
	// MOMENT (a snapshot — endpoint rows get edited) and the flow of the write.
	// All three are nil for a row nothing has stamped; that is historical
	// truth, not a value to guess.
	TranslatedByEndpointID *uuid.UUID `json:"translated_by_endpoint_id,omitempty"`
	TranslatedByModel      *string    `json:"translated_by_model,omitempty"`
	TranslatedByFlow       *string    `json:"translated_by_flow,omitempty"`
}

type CreateTranslatedChapterParams struct {
	TranslatedBookID uuid.UUID       `json:"translated_book_id"`
	ChapterID        uuid.UUID       `json:"chapter_id"`
	Ordinal          int             `json:"ordinal"`
	TranslatedTitle  *string         `json:"translated_title,omitempty"`
	TranslatedChunks json.RawMessage `json:"translated_chunks"`
	// Source must always be set explicitly (no DB default): ChapterSourceAgent
	// for translate/refactor jobs, ChapterSourceImport for imported translations.
	Source string `json:"source"`
	// §3.21 provenance of THIS write. Every writer sets what it knows: the
	// agent paths set all three, an import sets only the flow (there is no
	// model behind a human translation). Upsert writes these columns like
	// every other one, so leaving them nil records "unknown" — it does not
	// preserve what the row held before.
	TranslatedByEndpointID *uuid.UUID `json:"translated_by_endpoint_id,omitempty"`
	TranslatedByModel      *string    `json:"translated_by_model,omitempty"`
	TranslatedByFlow       *string    `json:"translated_by_flow,omitempty"`
}

// Provenance of a translated chapter (translated_chapters.source, §3.6).
const (
	ChapterSourceAgent  = "agent"  // produced by a translate/refactor job
	ChapterSourceImport = "import" // uploaded by a human as plain text
)

// ValidChapterSource reports whether s is a known provenance value.
func ValidChapterSource(s string) bool {
	return s == ChapterSourceAgent || s == ChapterSourceImport
}

// ChapterFlow* — the flow of the WRITE that produced the current text of a
// translated chapter (translated_chapters.translated_by_flow, §3.21). It is
// deliberately NOT the same vocabulary as the book's flow: `refactor` and
// `import` are writes a book-level flow cannot describe. Provenance is always
// the LAST writer, so a refactored chapter says `refactor`.
const (
	ChapterFlowAgent    = "agent"    // translate_chapter on the agent flow
	ChapterFlowHybrid   = "hybrid"   // translate_chapter on the hybrid flow
	ChapterFlowRefactor = "refactor" // refactor_chapter rewrote the text
	ChapterFlowImport   = "import"   // uploaded / fetched human translation
)

// ValidChapterFlow reports whether s is a known write flow.
func ValidChapterFlow(s string) bool {
	switch s {
	case ChapterFlowAgent, ChapterFlowHybrid, ChapterFlowRefactor, ChapterFlowImport:
		return true
	}
	return false
}
