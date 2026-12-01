package server

import (
	"github.com/forsen/llm_translator/internal/domain"
)

// SiteChapter is one chapter of a translation site's chapter list. B-53: the
// preview knows nothing else about it — the page itself is fetched by the
// import job, which is where the alignment lives now.
type SiteChapter struct {
	Number int // number the translation states (0 = none; those are dropped earlier)
	Title  string
	URL    string
}

// planSiteImport maps the chapters a translation site offers onto the book's
// original chapters by their number plus a global offset (§3.9 layer 1). Pure
// — no HTTP, no DB, no LLM.
//
// Layer 2 (the snippet aligner) is NOT part of the preview any more (B-53): it
// needs the translated text, and fetching one page per chapter is what capped
// an import at 50 chapters. Each import job aligns its own chapter and may
// place it on a different ordinal than the number suggests.
func planSiteImport(
	chapters []SiteChapter,
	offset int,
	originals map[int]*domain.OriginalChapter,
	existing map[int]bool,
	overwrite bool,
	skipMissing bool,
) ImportPlan {
	plan := ImportPlan{Offset: offset, Total: len(chapters), Rows: make([]ImportRow, 0, len(chapters))}

	for _, ch := range chapters {
		row := ImportRow{
			Number:  ch.Number,
			Ordinal: ch.Number + offset,
			Title:   ch.Title,
			URL:     ch.URL,
		}

		orig, hasOriginal := originals[row.Ordinal]
		if hasOriginal && orig.Title != nil {
			row.OriginalTitle = *orig.Title
		}

		switch {
		case !hasOriginal || row.Ordinal < 1:
			if skipMissing {
				row.Status = ImportStatusSkipped
				plan.SkippedCount++
			} else {
				row.Status = ImportStatusNoOriginal
				plan.NoOriginalCount++
			}
		case existing[row.Ordinal] && !overwrite:
			row.ChapterID = orig.ID
			row.Status = ImportStatusExists
			plan.ExistsCount++
		case existing[row.Ordinal]:
			row.ChapterID = orig.ID
			row.Status = ImportStatusOverwrite
			plan.OverwriteCount++
		default:
			row.ChapterID = orig.ID
			row.Status = ImportStatusOK
			plan.OKCount++
		}

		plan.Rows = append(plan.Rows, row)
	}

	return plan
}
