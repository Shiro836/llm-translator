package domain

import (
	"time"

	"github.com/google/uuid"
)

type Original struct {
	ID            uuid.UUID  `json:"id"`
	Title         string     `json:"title"`
	OriginalTitle *string    `json:"original_title,omitempty"`
	Author        *string    `json:"author,omitempty"`
	Description   *string    `json:"description,omitempty"`
	CoverURL      *string    `json:"cover_url,omitempty"`
	SourceLang    string     `json:"source_lang"`
	SourceURL     *string    `json:"source_url,omitempty"`
	Genres        []string   `json:"genres"`
	Status        string     `json:"status"`
	TotalChapters *int       `json:"total_chapters,omitempty"`
	LastFetchedAt *time.Time `json:"last_fetched_at,omitempty"`
	CreatedBy     *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type CreateOriginalParams struct {
	Title         string   `json:"title"`
	OriginalTitle *string  `json:"original_title,omitempty"`
	Author        *string  `json:"author,omitempty"`
	Description   *string  `json:"description,omitempty"`
	CoverURL      *string  `json:"cover_url,omitempty"`
	SourceLang    string   `json:"source_lang"`
	SourceURL     *string  `json:"source_url,omitempty"`
	Genres        []string `json:"genres,omitempty"`
	Status        string   `json:"status,omitempty"`
	TotalChapters *int     `json:"total_chapters,omitempty"`
}
