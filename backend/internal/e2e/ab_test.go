//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/google/uuid"
)

// mtRecorder keeps the RAW Qwen-MT output of the chapter a hybrid variant is
// currently translating — what the endpoint returned before the annotation
// pass touched it. Without it a hybrid A/B can see that paragraphs are missing
// but not whether MT or the annotator dropped them (§3.16).
type mtRecorder struct {
	mu   sync.Mutex
	last string
}

func (r *mtRecorder) put(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = s
}

// take returns the recorded output and clears it, so a chapter that never
// reached the MT endpoint cannot inherit the previous chapter's dump.
func (r *mtRecorder) take() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.last
	r.last = ""
	return s
}

// recordingMT is the production MT client with the recorder tapped in.
type recordingMT struct {
	inner translator.MTClient
	rec   *mtRecorder
}

func (m *recordingMT) Translate(ctx context.Context, req *llmclient.QwenMTRequest) (*llmclient.QwenMTResult, error) {
	res, err := m.inner.Translate(ctx, req)
	if res != nil {
		m.rec.put(res.Text)
	}
	return res, err
}

// TestABThinking translates the same N chapters with two endpoint configs
// (A: thinking disabled, B: thinking enabled) into two books — sequential per
// book (glossary continuity), the two books concurrently — and dumps the
// results for offline quality judging. Env: E2E_AB_OUT (dir), E2E_AB_CHAPTERS.
func TestABThinking(t *testing.T) {
	out := os.Getenv("E2E_AB_OUT")
	nRaw := os.Getenv("E2E_AB_CHAPTERS")
	if out == "" || nRaw == "" {
		t.Skip("A/B disabled: set E2E_AB_OUT and E2E_AB_CHAPTERS")
	}
	n, err := strconv.Atoi(nRaw)
	if err != nil || n <= 0 {
		t.Fatalf("E2E_AB_CHAPTERS invalid: %q", nRaw)
	}
	e := setup(t)
	if n > len(e.cnChapters) {
		t.Fatalf("only %d chapters in fixture", len(e.cnChapters))
	}
	ctx := context.Background()

	// A variant is an endpoint override: options (merged into requests) and,
	// optionally, a different provider (base_url/model/api_type + the NAME of an
	// env var holding the key — keys never appear in the JSON itself).
	type variant struct {
		name      string
		Options   json.RawMessage `json:"options"`
		BaseURL   string          `json:"base_url"`
		Model     string          `json:"model"`
		APIType   string          `json:"api_type"`
		APIKeyEnv string          `json:"api_key_env"`
		MaxOut    int             `json:"max_output_tokens"`
		// Flow selects the book flow: "" / "agent" (default) or "hybrid" — the
		// agent preps the glossary, the E2E_MT_* endpoint translates, the agent
		// annotates. Requires E2E_MT_*.
		Flow string `json:"flow"`
		// MTModel overrides the MT model of a hybrid variant (e.g.
		// "qwen-mt-plus") against the same E2E_MT_* base URL, key and output
		// limit, so one run can compare two MT models under identical code.
		MTModel string `json:"mt_model"`
	}
	// Defaults compare the two Responses-API providers at reasoning effort
	// "low" (§3.12): both OpenAI and DeepSeek take it as
	// {"reasoning":{"effort":"low"}} (verified live 2026-08-18).
	variants := []variant{
		{name: "luna_low", Options: json.RawMessage(`{"reasoning":{"effort":"low"}}`)},
		{name: "flash_low_responses", Options: json.RawMessage(`{"reasoning":{"effort":"low"}}`)},
	}
	// E2E_AB_VARIANTS overrides: JSON object name → {"options": {...},
	// "base_url", "model", "api_type", "api_key_env", "max_output_tokens",
	// "flow", "mt_model"}.
	//
	// B-66: every key is decoded into the struct and an unknown one is fatal.
	// The old parser accepted a BARE options object as a shorthand, which meant
	// {"hybrid_flash":{"flow":"hybrid"}} was read as an endpoint options blob —
	// the variant ran the agent flow while the run was labelled hybrid. A knob
	// that silently means something else is worse than no knob.
	if raw := os.Getenv("E2E_AB_VARIANTS"); raw != "" {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("E2E_AB_VARIANTS: %v", err)
		}
		variants = variants[:0]
		for name, rawV := range m {
			v := variant{name: name}
			dec := json.NewDecoder(bytes.NewReader(rawV))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&v); err != nil {
				t.Fatalf("E2E_AB_VARIANTS[%s]: %v (accepted keys: options, base_url, model, api_type, api_key_env, max_output_tokens, flow, mt_model)", name, err)
			}
			variants = append(variants, v)
		}
	}

	type chapterResult struct {
		Ordinal  int             `json:"ordinal"`
		Title    string          `json:"title"`
		Seconds  float64         `json:"seconds"`
		Usage    llmclient.Usage `json:"usage"`
		Error    string          `json:"error,omitempty"`
		Entries  int             `json:"glossary_entries_after"`
		ToolCall int             `json:"tool_calls"`
	}
	results := map[string][]chapterResult{}
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, v := range variants {
		v := v
		dir := filepath.Join(out, v.name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		params := &domain.CreateEndpointParams{
			Name:            "ab-" + v.name,
			BaseURL:         e.agentEndpoint.BaseURL,
			APIKey:          e.agentEndpoint.APIKey,
			APIType:         e.agentEndpoint.APIType,
			ModelName:       e.agentEndpoint.ModelName,
			MaxOutputTokens: e.agentEndpoint.MaxOutputTokens,
			MaxConcurrent:   1,
			Options:         v.Options,
		}
		if v.BaseURL != "" {
			params.BaseURL = v.BaseURL
		}
		if v.Model != "" {
			params.ModelName = v.Model
		}
		if v.APIType != "" {
			params.APIType = v.APIType
		}
		if v.MaxOut > 0 {
			params.MaxOutputTokens = v.MaxOut
		}
		if v.APIKeyEnv != "" {
			params.APIKey = os.Getenv(v.APIKeyEnv)
			if params.APIKey == "" {
				t.Fatalf("variant %s: env %s is empty", v.name, v.APIKeyEnv)
			}
		}
		if len(params.Options) == 0 {
			params.Options = json.RawMessage(`{}`)
		}
		ep, err := e.endpoints.Create(ctx, params)
		if err != nil {
			t.Fatalf("create endpoint %s: %v", v.name, err)
		}
		bookParams := &domain.CreateTranslatedBookParams{
			OriginalID: e.original.ID, Title: "AB " + v.name, TargetLang: "ru",
			Flow: domain.FlowAgent, AgentEndpointID: &ep.ID,
		}
		switch v.Flow {
		case "", domain.FlowAgent:
		case domain.FlowHybrid:
			if e.mtEndpoint == nil {
				t.Fatalf("variant %s: flow hybrid needs E2E_MT_BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS", v.name)
			}
			bookParams.Flow = domain.FlowHybrid
			mtID := e.mtEndpoint.ID
			if v.MTModel != "" {
				// Same provider, same key, same output limit — only the model
				// differs, so the pair isolates the MT model itself.
				mtEP, err := e.endpoints.Create(ctx, &domain.CreateEndpointParams{
					Name:            "ab-mt-" + v.name,
					BaseURL:         e.mtEndpoint.BaseURL,
					APIKey:          e.mtEndpoint.APIKey,
					APIType:         e.mtEndpoint.APIType,
					ModelName:       v.MTModel,
					MaxOutputTokens: e.mtEndpoint.MaxOutputTokens,
					MaxConcurrent:   1,
				})
				if err != nil {
					t.Fatalf("create mt endpoint %s (%s): %v", v.name, v.MTModel, err)
				}
				mtID = mtEP.ID
			}
			bookParams.TranslationEndpointID = &mtID
		default:
			t.Fatalf("variant %s: unknown flow %q", v.name, v.Flow)
		}
		book, err := e.bookSvc.Create(ctx, bookParams)
		if err != nil {
			t.Fatalf("create book %s: %v", v.name, err)
		}
		// Each variant gets its own Deps copy so the hybrid ones can tap the MT
		// client without touching the shared wiring.
		deps := e.deps
		rec := &mtRecorder{}
		if bookParams.Flow == domain.FlowHybrid {
			deps.NewMT = func(ep *domain.LLMEndpoint) translator.MTClient {
				return &recordingMT{inner: translator.DefaultMTFactory(ep), rec: rec}
			}
		}
		handler := translator.TranslateChapterHandler(deps)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				ch := e.cnChapters[i]
				res := chapterResult{Ordinal: ch.Ordinal}
				payload, _ := json.Marshal(translator.TranslateChapterPayload{TranslatedBookID: book.ID, ChapterID: ch.ID, Ordinal: ch.Ordinal})
				jctx, cancel := context.WithTimeout(ctx, jobTimeout)
				start := time.Now()
				jerr := handler(jctx, &domain.Job{ID: uuid.New(), JobType: "translate_chapter", Payload: payload})
				cancel()
				res.Seconds = time.Since(start).Seconds()
				// Dump the raw MT translation next to the published text, for
				// failed chapters too — a chapter that failed its publish gates
				// is exactly the one whose MT output you want to read.
				if raw := rec.take(); raw != "" {
					_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.mt.txt", ch.Ordinal)), []byte(raw+"\n"), 0o644)
				}
				if jerr != nil {
					res.Error = jerr.Error()
					t.Logf("%s ch.%d FAILED after %.0fs: %v", v.name, ch.Ordinal, res.Seconds, jerr)
				} else {
					tc, _ := e.translated.GetByBookAndChapter(ctx, book.ID, ch.ID)
					if tc != nil {
						res.Title = derefString(tc.TranslatedTitle)
						cs, _ := chunks.Parse(tc.TranslatedChunks)
						entries, _ := e.glossaries.GetEntriesByIDs(ctx, chunks.EntryIDs(cs))
						text := chunks.PlainText(cs, entries)
						_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", ch.Ordinal)), []byte(res.Title+"\n\n"+text+"\n"), 0o644)
						if log, _ := e.logs.GetByChapterID(ctx, tc.ID); log != nil {
							_ = json.Unmarshal(log.TokenUsage, &res.Usage)
							var calls []json.RawMessage
							_ = json.Unmarshal(log.ToolCallsLog, &calls)
							res.ToolCall = len(calls)
						}
					}
					g := e.autoGlossary(t, book.ID)
					res.Entries, _ = e.glossaries.CountEntries(ctx, g.ID)
					t.Logf("%s ch.%d ok in %.0fs, tokens=%d, entries=%d", v.name, ch.Ordinal, res.Seconds, res.Usage.TotalTokens, res.Entries)
				}
				mu.Lock()
				results[v.name] = append(results[v.name], res)
				mu.Unlock()
			}
			// Dump the glossary.
			g := e.autoGlossary(t, book.ID)
			entries, _ := e.glossaries.ListEntries(ctx, g.ID)
			var sb strings.Builder
			for _, en := range entries {
				cat := ""
				if en.Category != nil {
					cat = string(*en.Category)
				}
				fmt.Fprintf(&sb, "%s → %s [%s] number=%s sg:%s pl:%s\n", en.TermOriginal, en.TermTranslated, cat,
					en.Number(), strings.Join(en.Singular, "|"), strings.Join(en.Plural, "|"))
			}
			_ = os.WriteFile(filepath.Join(dir, "glossary.txt"), []byte(sb.String()), 0o644)
		}()
	}
	wg.Wait()

	b, _ := json.MarshalIndent(results, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "summary.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, rs := range results {
		var tokens, secs float64
		fails := 0
		for _, r := range rs {
			tokens += float64(r.Usage.TotalTokens)
			secs += r.Seconds
			if r.Error != "" {
				fails++
			}
		}
		t.Logf("%s: chapters=%d fails=%d tokens=%.0f time=%.0fs", name, len(rs), fails, tokens, secs)
	}
}
