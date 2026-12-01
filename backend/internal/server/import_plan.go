package server

import (
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/importer"
	"github.com/google/uuid"
)

// ImportStatus is the per-chapter verdict of an import plan (§3.6).
type ImportStatus string

const (
	// ImportStatusOK — the chapter has an original and no translation yet.
	ImportStatusOK ImportStatus = "ok"
	// ImportStatusNoOriginal — no original chapter at the target ordinal. The
	// FK translated_chapters.chapter_id makes this unstorable; it blocks the
	// whole import unless the user asked to skip missing chapters.
	ImportStatusNoOriginal ImportStatus = "no_original"
	// ImportStatusExists — the ordinal already has a translation; skipped.
	ImportStatusExists ImportStatus = "exists"
	// ImportStatusOverwrite — same, but the user asked to overwrite.
	ImportStatusOverwrite ImportStatus = "overwrite"
	// ImportStatusSkipped — no original, and the user asked to skip those.
	ImportStatusSkipped ImportStatus = "skipped"
)

// ImportRow is one line of the preview table: what the upload offers, where it
// would land, and what will happen to it.
type ImportRow struct {
	Number        int    // chapter number as stated by the upload
	Ordinal       int    // target ordinal = Number + offset
	Title         string // title from the upload ("" when the upload has none)
	OriginalTitle string // title of the original chapter at that ordinal
	Status        ImportStatus
	ChapterID     uuid.UUID // original chapter to attach to (nil UUID when none)
	Text          string    // chapter body, carried to the commit step

	// Site import only (§3.9). The file import leaves it empty. The alignment
	// verdicts that used to live here are gone with B-53: the aligner runs in
	// the import job, not in the preview.
	URL string // chapter URL on the translation site
}

// ImportPlan is the alignment of an upload against a book's original chapters.
type ImportPlan struct {
	Rows            []ImportRow
	Offset          int
	Total           int
	OKCount         int
	OverwriteCount  int
	ExistsCount     int
	NoOriginalCount int
	SkippedCount    int
}

// planImport aligns the parsed upload against the book: target ordinal =
// chapter number + offset. Pure — no DB, no HTTP.
//
// originals is keyed by ordinal, existing holds the ordinals that already have
// a translation. overwrite lets the import replace those; skipMissing turns
// chapters without an original from a blocker into a skipped row.
func planImport(
	chapters []importer.Chapter,
	offset int,
	originals map[int]*domain.OriginalChapter,
	existing map[int]bool,
	overwrite bool,
	skipMissing bool,
) ImportPlan {
	plan := ImportPlan{Offset: offset, Total: len(chapters), Rows: make([]ImportRow, 0, len(chapters))}

	for _, ch := range chapters {
		ordinal := ch.Number + offset
		row := ImportRow{
			Number:  ch.Number,
			Ordinal: ordinal,
			Title:   ch.Title,
			Text:    ch.Text,
		}

		orig, ok := originals[ordinal]
		switch {
		case !ok || ordinal < 1:
			if skipMissing {
				row.Status = ImportStatusSkipped
				plan.SkippedCount++
			} else {
				row.Status = ImportStatusNoOriginal
				plan.NoOriginalCount++
			}
		case existing[ordinal] && !overwrite:
			row.ChapterID = orig.ID
			row.Status = ImportStatusExists
			plan.ExistsCount++
		case existing[ordinal]:
			row.ChapterID = orig.ID
			row.Status = ImportStatusOverwrite
			plan.OverwriteCount++
		default:
			row.ChapterID = orig.ID
			row.Status = ImportStatusOK
			plan.OKCount++
		}
		if orig != nil && orig.Title != nil {
			row.OriginalTitle = *orig.Title
		}

		plan.Rows = append(plan.Rows, row)
	}

	return plan
}

// Importable returns the rows the commit step writes (ok + overwrite).
func (p ImportPlan) Importable() []ImportRow {
	var out []ImportRow
	for _, r := range p.Rows {
		if r.Status == ImportStatusOK || r.Status == ImportStatusOverwrite {
			out = append(out, r)
		}
	}
	return out
}

// Blocked returns the rows that have no original chapter to attach to.
func (p ImportPlan) Blocked() []ImportRow {
	var out []ImportRow
	for _, r := range p.Rows {
		if r.Status == ImportStatusNoOriginal {
			out = append(out, r)
		}
	}
	return out
}

// Refused reports whether the import must be rejected as a whole: chapters
// without an original would silently disappear, so the user has to either fix
// the offset or tick "skip missing".
func (p ImportPlan) Refused() bool { return p.NoOriginalCount > 0 }
