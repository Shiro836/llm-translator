package translator

import (
	"context"
	"encoding/json"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/embedder"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
)

// Consumer-side interfaces: the translator package declares exactly what it
// needs from storage so handlers and tools can be unit-tested with fakes.
// The concrete *storage.*Repo types satisfy these unchanged.

// GlossaryStore is the glossary as a running job sees it (§3.15). Every read a
// job's tools make is scoped: committed rows plus the drafts of THIS job.
// Entries created during the run are drafts (CreateGlossaryEntryParams.DraftJobID)
// and updates to already committed entries are staged; PromoteDrafts commits
// both in the transaction that publishes the chapter, DiscardDrafts throws them
// away. The committed-only reads (GetEntriesByIDs) are the ones that look at an
// ALREADY published translation.
type GlossaryStore interface {
	ListByBookAttachment(ctx context.Context, translatedBookID uuid.UUID) ([]domain.Glossary, error)
	CreateEntry(ctx context.Context, p *domain.CreateGlossaryEntryParams) (*domain.GlossaryEntry, error)
	FindByOriginalTermInScope(ctx context.Context, glossaryID uuid.UUID, term string, scope domain.GlossaryScope) (*domain.GlossaryEntry, error)
	// FindByTranslatedTermInScope finds an entry by its TRANSLATED term
	// (case-insensitively) — the dedupe guard of propose_glossary_entry.
	FindByTranslatedTermInScope(ctx context.Context, glossaryID uuid.UUID, term string, scope domain.GlossaryScope) (*domain.GlossaryEntry, error)
	SearchEntriesInScope(ctx context.Context, glossaryID uuid.UUID, query string, scope domain.GlossaryScope) ([]domain.GlossaryEntry, error)
	SemanticSearchInScope(ctx context.Context, glossaryIDs []uuid.UUID, embedding pgvector.Vector, limit int, scope domain.GlossaryScope) ([]domain.GlossaryEntry, error)
	ListEntriesInScope(ctx context.Context, glossaryID uuid.UUID, scope domain.GlossaryScope) ([]domain.GlossaryEntry, error)
	GetEntryByIDInScope(ctx context.Context, id uuid.UUID, scope domain.GlossaryScope) (*domain.GlossaryEntry, error)
	GetEntriesByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*domain.GlossaryEntry, error)
	UpdateEntryInScope(ctx context.Context, e *domain.GlossaryEntry, scope domain.GlossaryScope) error
	// PromoteDrafts commits the job's drafts and staged updates and returns
	// draft id → committed id for the drafts that lost a race, so the chapter
	// chunks can be remapped before they are written.
	PromoteDrafts(ctx context.Context, jobID uuid.UUID) (map[uuid.UUID]uuid.UUID, error)
	DiscardDrafts(ctx context.Context, jobID uuid.UUID) (domain.DraftDiscardCounts, error)
}

type ChapterStore interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error)
	GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error)
	SearchByText(ctx context.Context, originalID uuid.UUID, query string, limit int, beforeOrdinal int) ([]domain.ChapterSnippet, error)
}

type TranslatedChapterStore interface {
	Upsert(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error)
	// GetByBookAndChapter returns the existing translation of one original
	// chapter in one book, or (nil, nil) if it was never translated/imported.
	GetByBookAndChapter(ctx context.Context, bookID, chapterID uuid.UUID) (*domain.TranslatedChapter, error)
	// UpdateChunks re-writes only the chunks of an existing row (B-61): the
	// populate pass re-annotates a translation it did not author, so title,
	// provenance, translated_at and the quality verdict must survive it.
	UpdateChunks(ctx context.Context, id uuid.UUID, chunks json.RawMessage) error
}

type BookStore interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error)
}

type OriginalStore interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error)
}

type EndpointStore interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error)
}

type LogStore interface {
	Create(ctx context.Context, l *domain.TranslationLog) (*domain.TranslationLog, error)
}

type EventPublisher interface {
	Publish(topic string, evt events.Event) error
}

// MTClient is a dedicated machine-translation client (Qwen-MT today).
type MTClient interface {
	Translate(ctx context.Context, req *llmclient.QwenMTRequest) (*llmclient.QwenMTResult, error)
}

// LLMFactory builds the agent client for an endpoint. It returns an error
// because api_type selects the dialect (§3.12) and an unknown one is a
// configuration error, never something to fall back from.
type LLMFactory func(ep *domain.LLMEndpoint) (llmclient.Client, error)
type MTFactory func(ep *domain.LLMEndpoint) MTClient

// TxRunner runs fn inside ONE database transaction, passing a context the
// repositories pick the transaction up from (storage.Tx / internal/dbtx).
// §3.15 needs it: promoting the run's glossary drafts and upserting the
// chapter that references them is a single atomic step.
type TxRunner func(ctx context.Context, fn func(ctx context.Context) error) error

// Deps bundles everything a translator job handler needs.
type Deps struct {
	Endpoints          EndpointStore
	Books              BookStore
	Originals          OriginalStore
	Chapters           ChapterStore
	TranslatedChapters TranslatedChapterStore
	Glossaries         GlossaryStore
	Logs               LogStore
	Embed              embedder.EmbedFunc // nil → semantic search unavailable
	Bus                EventPublisher
	NewLLM             LLMFactory
	NewMT              MTFactory
	// Tx is required: every publish path commits the chapter and the job's
	// glossary drafts together (§3.15). No default, no fallback — a handler
	// wired without it fails immediately.
	Tx TxRunner
}

// DefaultLLMFactory wires the production llmclient adapters.
func DefaultLLMFactory(ep *domain.LLMEndpoint) (llmclient.Client, error) {
	return llmclient.FromEndpoint(ep)
}

// DefaultMTFactory wires the production Qwen-MT client.
func DefaultMTFactory(ep *domain.LLMEndpoint) MTClient {
	return llmclient.NewQwenMT(ep.BaseURL, ep.APIKey, ep.ModelName)
}
