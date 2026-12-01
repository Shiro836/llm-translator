//go:build integration

package storage_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// §3.7: max_output_tokens is a NOT NULL column every read path must carry —
// the agent loop refuses to run without it, so a round trip that loses the
// value would break every job on that endpoint.
func TestEndpointMaxOutputTokensRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo := storage.NewEndpointRepo(db)

	created, err := repo.Create(ctx, &domain.CreateEndpointParams{
		Name:            "agent-" + uuid.NewString(),
		BaseURL:         "https://api.deepseek.com",
		APIKey:          "sk-test",
		APIType:         "deepseek",
		ModelName:       "deepseek-v4-flash",
		MaxOutputTokens: 32768,
		MaxConcurrent:   4,
		Options:         json.RawMessage(`{"reasoning_effort":"low"}`),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.MaxOutputTokens != 32768 {
		t.Errorf("created max_output_tokens = %d, want 32768", created.MaxOutputTokens)
	}

	got, err := repo.GetByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil || got.MaxOutputTokens != 32768 {
		t.Fatalf("get returned %+v, want max_output_tokens 32768", got)
	}
	var opts map[string]any
	if err := json.Unmarshal(got.Options, &opts); err != nil {
		t.Fatalf("options are not JSON: %v", err)
	}
	if opts["reasoning_effort"] != "low" {
		t.Errorf("options = %s", got.Options)
	}

	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var found bool
	for _, e := range list {
		if e.ID == created.ID {
			found = true
			if e.MaxOutputTokens != 32768 {
				t.Errorf("list max_output_tokens = %d, want 32768", e.MaxOutputTokens)
			}
		}
	}
	if !found {
		t.Fatalf("created endpoint missing from List")
	}

	raised := 65536
	updated, err := repo.Update(ctx, created.ID, &domain.UpdateEndpointParams{MaxOutputTokens: &raised})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.MaxOutputTokens != 65536 {
		t.Errorf("updated max_output_tokens = %d, want 65536", updated.MaxOutputTokens)
	}

	// The column is NOT NULL: an insert without a limit must be refused by the
	// database, not silently defaulted.
	if _, err := repo.Create(ctx, &domain.CreateEndpointParams{
		Name:      "no-limit-" + uuid.NewString(),
		BaseURL:   "https://example.invalid",
		APIKey:    "sk-test",
		APIType:   "openai",
		ModelName: "m",
	}); err == nil {
		t.Error("insert without max_output_tokens succeeded, want a NOT NULL violation")
	}
}
