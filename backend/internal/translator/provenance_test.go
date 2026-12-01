package translator

import (
	"errors"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// wantProvenance asserts the provenance stamped on the n-th saved chapter.
func wantProvenance(t *testing.T, saved *domain.TranslatedChapter, epID *uuid.UUID, model, flow string) {
	t.Helper()
	switch {
	case epID == nil && saved.TranslatedByEndpointID != nil:
		t.Errorf("endpoint id = %v, want nil", saved.TranslatedByEndpointID)
	case epID != nil && (saved.TranslatedByEndpointID == nil || *saved.TranslatedByEndpointID != *epID):
		t.Errorf("endpoint id = %v, want %v", saved.TranslatedByEndpointID, *epID)
	}
	if model == "" {
		if saved.TranslatedByModel != nil {
			t.Errorf("model = %v, want nil", saved.TranslatedByModel)
		}
	} else if saved.TranslatedByModel == nil || *saved.TranslatedByModel != model {
		t.Errorf("model = %v, want %q", saved.TranslatedByModel, model)
	}
	if saved.TranslatedByFlow == nil || *saved.TranslatedByFlow != flow {
		t.Errorf("flow = %v, want %q", saved.TranslatedByFlow, flow)
	}
}

// §3.21: a chapter records which endpoint/model/flow produced it.
func TestTranslateChapter_RecordsAgentProvenance(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	wantProvenance(t, f.tcs.saved[0], &f.agentEP.ID, "agent-model", domain.ChapterFlowAgent)
}

// The hybrid flow is two models: the agent that prepped and annotated, and the
// MT endpoint that actually translated. Both belong in the snapshot; the
// endpoint id is the AGENT's (the MT endpoint is the book's, not a choice made
// per batch).
func TestTranslateChapter_HybridRecordsBothModels(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "Линь Фэн пришёл."},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	wantProvenance(t, f.tcs.saved[0], &f.agentEP.ID, "agent-model + mt-model", domain.ChapterFlowHybrid)
}

// A refactor rewrote the text, so it owns the provenance from then on.
func TestRefactorChapter_RecordsRefactorProvenance(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн явился к нам.")}

	if err := f.runRefactor("сделай живее"); err != nil {
		t.Fatalf("run refactor: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	wantProvenance(t, f.tcs.saved[0], &f.agentEP.ID, "agent-model", domain.ChapterFlowRefactor)
}

// §3.21: the batch may name its own endpoint. The job uses it for the agent
// run AND records it — the book's endpoint is untouched.
func TestTranslateChapter_PayloadEndpointOverridesBookEndpoint(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	other := &domain.LLMEndpoint{
		ID: uuid.New(), Name: "challenger", APIType: "openai",
		ModelName: "glm-5.3-flash", MaxOutputTokens: 4096,
	}
	f.deps.Endpoints.(*fakeEndpointStore).eps[other.ID] = other
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	err := f.runJob(f.jobWith(TranslateChapterPayload{
		TranslatedBookID: f.book.ID, ChapterID: f.chapter.ID, Ordinal: 1,
		EndpointID: &other.ID,
	}))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.llmEndpoints) == 0 || f.llmEndpoints[0].ID != other.ID {
		t.Fatalf("agent client built for %+v, want the payload endpoint %s", f.llmEndpoints, other.ID)
	}
	if f.llm.requests[0].MaxOutputTokens != other.MaxOutputTokens {
		t.Errorf("max output tokens = %d, want the payload endpoint's %d",
			f.llm.requests[0].MaxOutputTokens, other.MaxOutputTokens)
	}
	wantProvenance(t, f.tcs.saved[0], &other.ID, "glm-5.3-flash", domain.ChapterFlowAgent)
	if f.book.AgentEndpointID == nil || *f.book.AgentEndpointID != f.agentEP.ID {
		t.Errorf("book endpoint = %v, want it untouched (%s)", f.book.AgentEndpointID, f.agentEP.ID)
	}
}

// An endpoint named in the payload that no longer exists is a configuration
// error the job must announce — never a silent fall back to the book's.
func TestTranslateChapter_PayloadEndpointNotFound_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	missing := uuid.New()
	err := f.runJob(f.jobWith(TranslateChapterPayload{
		TranslatedBookID: f.book.ID, ChapterID: f.chapter.ID, Ordinal: 1,
		EndpointID: &missing,
	}))
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Errorf("error = %T %v, want PermanentError", err, err)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter saved with a missing endpoint: %+v", f.tcs.saved)
	}
	if len(f.llmEndpoints) != 0 {
		t.Errorf("an agent client was built anyway: %+v", f.llmEndpoints)
	}
}

// The batch may also name its own flow: a hybrid book can translate one range
// with the agent flow without changing the book.
func TestTranslateChapter_PayloadFlowOverridesBookFlow(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	err := f.runJob(f.jobWith(TranslateChapterPayload{
		TranslatedBookID: f.book.ID, ChapterID: f.chapter.ID, Ordinal: 1,
		Flow: domain.FlowAgent,
	}))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.mt.requests) != 0 {
		t.Errorf("MT endpoint called %d times, want 0 on the agent flow", len(f.mt.requests))
	}
	wantProvenance(t, f.tcs.saved[0], &f.agentEP.ID, "agent-model", domain.ChapterFlowAgent)
	if f.book.Flow != FlowHybrid {
		t.Errorf("book flow = %q, want it untouched", f.book.Flow)
	}
}

// An unknown flow in the payload is a configuration error (B-14/B-16), not a
// reason to guess.
func TestTranslateChapter_PayloadUnknownFlow_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	err := f.runJob(f.jobWith(TranslateChapterPayload{
		TranslatedBookID: f.book.ID, ChapterID: f.chapter.ID, Ordinal: 1,
		Flow: "telepathy",
	}))
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Errorf("error = %T %v, want PermanentError", err, err)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter saved with an unknown flow: %+v", f.tcs.saved)
	}
}
