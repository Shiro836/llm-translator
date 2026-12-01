package domain

import (
	"time"

	"github.com/google/uuid"
)

// Flow ids — stored as text in translated_books.flow. They live in domain so
// every layer (service validation, translator, handlers) reads them from one
// place; the translator package aliases these constants (B-16).
const (
	FlowAgent  = "agent"  // agent translates with tools, publishes via publish_chapter
	FlowHybrid = "hybrid" // agent preps glossary → translation endpoint translates → agent annotates
)

// ValidFlow reports whether id is a known flow. No fallback: an unknown or
// empty flow is a validation error, not a reason to guess (B-14/B-16).
func ValidFlow(id string) bool {
	switch id {
	case FlowAgent, FlowHybrid:
		return true
	}
	return false
}

type TranslatedBook struct {
	ID                    uuid.UUID  `json:"id"`
	OriginalID            uuid.UUID  `json:"original_id"`
	Title                 string     `json:"title"`
	Author                *string    `json:"author,omitempty"`
	Description           *string    `json:"description,omitempty"`
	TargetLang            string     `json:"target_lang"`
	CoverURL              *string    `json:"cover_url,omitempty"`
	Flow                  string     `json:"flow"`
	AgentEndpointID       *uuid.UUID `json:"agent_endpoint_id,omitempty"`
	TranslationEndpointID *uuid.UUID `json:"translation_endpoint_id,omitempty"`
	PromptOverride        *string    `json:"prompt_override,omitempty"`
	ParentBookID          *uuid.UUID `json:"parent_book_id,omitempty"`
	ForkFromChapterID     *uuid.UUID `json:"fork_from_chapter_id,omitempty"`
	ForkedAt              *time.Time `json:"forked_at,omitempty"`
	CreatedBy             *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

type CreateTranslatedBookParams struct {
	OriginalID            uuid.UUID  `json:"original_id"`
	Title                 string     `json:"title"`
	Author                *string    `json:"author,omitempty"`
	Description           *string    `json:"description,omitempty"`
	TargetLang            string     `json:"target_lang"`
	CoverURL              *string    `json:"cover_url,omitempty"`
	Flow                  string     `json:"flow"`
	AgentEndpointID       *uuid.UUID `json:"agent_endpoint_id,omitempty"`
	TranslationEndpointID *uuid.UUID `json:"translation_endpoint_id,omitempty"`
	PromptOverride        *string    `json:"prompt_override,omitempty"`
	ParentBookID          *uuid.UUID `json:"parent_book_id,omitempty"`
	ForkFromChapterID     *uuid.UUID `json:"fork_from_chapter_id,omitempty"`
	CreatedBy             *uuid.UUID `json:"created_by,omitempty"`
}

type UpdateTranslatedBookParams struct {
	Title          *string `json:"title,omitempty"`
	Author         *string `json:"author,omitempty"`
	Description    *string `json:"description,omitempty"`
	CoverURL       *string `json:"cover_url,omitempty"`
	PromptOverride *string `json:"prompt_override,omitempty"`
}
