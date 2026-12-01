package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type TranslationLog struct {
	ID                  uuid.UUID       `json:"id"`
	TranslatedChapterID uuid.UUID       `json:"translated_chapter_id"`
	ToolCallsLog        json.RawMessage `json:"tool_calls_log,omitempty"`
	TokenUsage          json.RawMessage `json:"token_usage,omitempty"`
	CostUSD             *float64        `json:"cost_usd,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
}
