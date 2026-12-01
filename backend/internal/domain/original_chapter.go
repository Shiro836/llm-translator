package domain

import (
	"time"

	"github.com/google/uuid"
)

type SortOrder int

const (
	SortAsc SortOrder = iota
	SortDesc
)

type OriginalChapter struct {
	ID         uuid.UUID `json:"id"`
	OriginalID uuid.UUID `json:"original_id"`
	Ordinal    int       `json:"ordinal"`
	Title      *string   `json:"title,omitempty"`
	RawText    string    `json:"raw_text"`
	SourceURL  *string   `json:"source_url,omitempty"`
	FetchedAt  time.Time `json:"fetched_at"`
}

type CreateOriginalChapterParams struct {
	OriginalID uuid.UUID `json:"original_id"`
	Ordinal    int       `json:"ordinal"`
	Title      *string   `json:"title,omitempty"`
	RawText    string    `json:"raw_text"`
	SourceURL  *string   `json:"source_url,omitempty"`
}

// ChapterSnippet is a search result with context around the match.
type ChapterSnippet struct {
	Ordinal int    `json:"ordinal"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}
