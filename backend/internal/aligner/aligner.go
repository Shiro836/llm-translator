// Package aligner is layer 2 of the import alignment (§3.9): a cheap, batched
// LLM pass that matches translated (RU) chapters to the original chapters by
// their opening sentences, and flags pairs that look wrong.
//
// It only proposes a mapping and a quality verdict — it never writes anything.
// Layer 1 (the chapter number the translation states) provides the candidate
// window; layer 3 (a full-text agent) is future work.
package aligner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/forsen/llm_translator/internal/llmclient"
)

// Quality verdicts the model may return per pair.
const (
	QualityOK         = "ok"
	QualitySuspicious = "suspicious"
)

// defaultBatchSize is how many RU chapters go into one LLM call (§3.9: ~25 →
// ~240 calls for a 6000-chapter book).
const defaultBatchSize = 25

// maxOpeningRunes caps the snippet taken from a chapter's beginning.
const maxOpeningRunes = 400

// Candidate is one original chapter the RU chapter could correspond to.
// Opening places the chapter, Closing shows where it ends — the pair is what
// makes a silently truncated translation visible.
type Candidate struct {
	Ordinal int    // ordinal of the original chapter
	Title   string // original title ("" when the source has none)
	Opening string
	Closing string
}

// Item is one translated chapter to place, with the candidates the caller
// considers possible (a window around the expected ordinal).
type Item struct {
	Number     int // chapter number the translation states
	Title      string
	Opening    string
	Closing    string
	Candidates []Candidate
}

// AlignRequest is one alignment run.
type AlignRequest struct {
	Pairs []Item
	// BatchSize is how many items go into one LLM call; 0 → defaultBatchSize.
	BatchSize int
	// MaxOutputTokens is the endpoint's max_output_tokens (§3.7). Required —
	// the aligner has no default (B-46).
	MaxOutputTokens int
}

// Match is the verdict for one translated chapter. CN is the ordinal of the
// matched original chapter, or 0 when the model found none among the
// candidates (a gap, a merge or a split — layer 3's job).
//
// Cut means the translated text ends before the matched original does: the site
// is an auth wall and serves truncated chapters to sessions it does not accept,
// with no marker in the HTML. A cut chapter is a broken fetch, not a bad
// translation — it must not be stored.
type Match struct {
	RU      int
	CN      int
	Quality string
	Cut     bool
	Note    string
}

// Matched reports whether the model picked an original chapter.
func (m Match) Matched() bool { return m.CN > 0 }

// Suspicious reports whether the model flagged the pair.
func (m Match) Suspicious() bool { return m.Quality == QualitySuspicious }

// AlignResult holds one Match per requested chapter number.
type AlignResult struct {
	Matches map[int]Match
}

// Opening reduces a chapter to the snippet that identifies it: the first few
// sentences, at most maxOpeningRunes runes, on one line.
func Opening(text string) string {
	flat := strings.Join(strings.Fields(text), " ")
	runes := []rune(flat)
	if len(runes) <= maxOpeningRunes {
		return flat
	}
	cut := string(runes[:maxOpeningRunes])
	// Prefer to end on a sentence boundary inside the cut.
	if i := strings.LastIndexAny(cut, ".!?。！？"); i > 0 {
		return strings.TrimSpace(cut[:i+len(string(cut[i]))])
	}
	return strings.TrimSpace(cut)
}

// Closing is the mirror of Opening: the LAST sentences of a chapter, at most
// maxOpeningRunes runes. Comparing closings is how a silently truncated fetch
// (auth wall) is caught — the opening of a cut chapter is perfectly normal.
func Closing(text string) string {
	flat := strings.Join(strings.Fields(text), " ")
	runes := []rune(flat)
	if len(runes) <= maxOpeningRunes {
		return flat
	}
	tail := string(runes[len(runes)-maxOpeningRunes:])
	// Prefer to start on a sentence boundary inside the tail.
	if i := strings.IndexAny(tail, ".!?。！？"); i >= 0 && i+1 < len(tail) {
		return strings.TrimSpace(tail[i+len(string([]rune(tail[i:])[0])):])
	}
	return strings.TrimSpace(tail)
}

// alignSystemPrompt is deliberately in Russian, like the translator prompts.
const alignSystemPrompt = `Ты — редактор, который сопоставляет главы перевода веб-новеллы с главами оригинала.

Тебе дают список глав ПЕРЕВОДА (ru): номер, заголовок, НАЧАЛО (первые предложения) и КОНЕЦ (последние предложения).
Для каждой — список КАНДИДАТОВ из оригинала (cn): порядковый номер, заголовок, НАЧАЛО и КОНЕЦ.

Для каждой главы перевода определи, какой главе оригинала она соответствует:
- "cn" — порядковый номер ОДНОГО из перечисленных для этой главы кандидатов, либо null, если ни один не подходит
  (перевод пропустил главу, объединил две главы в одну или разбил одну на две).
- Никогда не указывай номер, которого нет в списке кандидатов этой главы. Не придумывай номера.

## Обрыв текста (cut)
Сайт перевода отдаёт главу ЦЕЛИКОМ только авторизованному пользователю. Если сессия не принята
(куки отсутствуют или истекли), сайт молча отдаёт УРЕЗАННУЮ главу: начало то же самое, но текст
обрывается на середине, без всякого предупреждения. Понять это можно только по концу текста.

- "cut": true — КОНЕЦ главы перевода не соответствует концу выбранной главы оригинала: перевод
  обрывается раньше, на середине сцены, оригинал продолжается дальше.
- "cut": false — конец перевода соответствует концу оригинала (та же сцена, та же реплика, тот же итог),
  либо ты не выбрал ни одну главу оригинала ("cn": null).
Ставь "cut": true только когда обрыв очевиден. Разница в формулировках и порядок слов — это не обрыв.

Дополнительно оцени качество пары:
- "quality": "ok" — начало перевода явно соответствует началу оригинала;
- "quality": "suspicious" — если есть сомнения: в переводе остались иероглифы, начало не соответствует
  оригиналу, текст обрывается, абзацы пропущены или объединены, содержание явно из другой главы.
- "note" — одна короткая строка с причиной для "suspicious" или для "cut": true, иначе пустая строка.

## Формат ответа
Ответ — СТРОГО валидный JSON-массив, без пояснений, без markdown, без комментариев:
[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""},{"ru":2,"cn":null,"quality":"suspicious","cut":false,"note":"начало не совпадает"}]

Ровно один объект на каждую главу перевода из запроса, в том же порядке. Никакого текста вокруг массива.`

// Align matches every item to one of its candidates. It fails instead of
// guessing: an answer that is not valid JSON, misses a chapter, invents an
// ordinal or an unknown quality is an error.
func Align(ctx context.Context, llm llmclient.Client, req AlignRequest) (AlignResult, error) {
	if llm == nil {
		return AlignResult{}, fmt.Errorf("aligner: no LLM client")
	}
	if len(req.Pairs) == 0 {
		return AlignResult{}, fmt.Errorf("aligner: nothing to align")
	}
	// No fallback: the limit comes from the endpoint row (§3.7, B-46).
	if req.MaxOutputTokens <= 0 {
		return AlignResult{}, fmt.Errorf("aligner: max_output_tokens is required (set it on the endpoint)")
	}
	for _, it := range req.Pairs {
		if it.Number <= 0 {
			return AlignResult{}, fmt.Errorf("aligner: chapter number must be > 0, got %d", it.Number)
		}
		if len(it.Candidates) == 0 {
			return AlignResult{}, fmt.Errorf("aligner: chapter %d has no candidates to choose from", it.Number)
		}
	}

	batchSize := req.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}

	result := AlignResult{Matches: make(map[int]Match, len(req.Pairs))}
	for start := 0; start < len(req.Pairs); start += batchSize {
		end := min(start+batchSize, len(req.Pairs))
		batch := req.Pairs[start:end]

		resp, err := llm.Complete(ctx, &llmclient.Request{
			Instructions: alignSystemPrompt,
			Input: []llmclient.Item{
				llmclient.UserItem(renderBatch(batch)),
			},
			MaxOutputTokens: req.MaxOutputTokens,
		})
		if err != nil {
			return AlignResult{}, fmt.Errorf("aligner: chapters %d-%d: %w", batch[0].Number, batch[len(batch)-1].Number, err)
		}
		if resp.Truncated {
			return AlignResult{}, fmt.Errorf(
				"aligner: chapters %d-%d: the answer hit max_output_tokens (%d) — raise the endpoint's max_output_tokens or lower the batch size",
				batch[0].Number, batch[len(batch)-1].Number, req.MaxOutputTokens)
		}

		matches, err := parseAlignResponse(resp.Text, batch)
		if err != nil {
			return AlignResult{}, fmt.Errorf("aligner: chapters %d-%d: %w", batch[0].Number, batch[len(batch)-1].Number, err)
		}
		for _, m := range matches {
			result.Matches[m.RU] = m
		}
	}

	return result, nil
}

// renderBatch writes the user message for one batch.
func renderBatch(batch []Item) string {
	var b strings.Builder
	b.WriteString("Сопоставь следующие главы перевода с оригиналом.\n")
	b.WriteString("Ответ — JSON-массив из ")
	fmt.Fprintf(&b, "%d объектов вида {\"ru\":N,\"cn\":M|null,\"quality\":\"ok\"|\"suspicious\",\"cut\":true|false,\"note\":\"\"}.\n", len(batch))

	for _, it := range batch {
		fmt.Fprintf(&b, "\n=== ГЛАВА ПЕРЕВОДА ru=%d\n", it.Number)
		if it.Title != "" {
			fmt.Fprintf(&b, "Заголовок: %s\n", it.Title)
		}
		fmt.Fprintf(&b, "Начало: %s\n", it.Opening)
		fmt.Fprintf(&b, "Конец: %s\n", it.Closing)
		b.WriteString("Кандидаты из оригинала:\n")
		for _, c := range it.Candidates {
			fmt.Fprintf(&b, "- cn=%d", c.Ordinal)
			if c.Title != "" {
				fmt.Fprintf(&b, " | заголовок: %s", c.Title)
			}
			fmt.Fprintf(&b, " | начало: %s | конец: %s\n", c.Opening, c.Closing)
		}
	}

	return b.String()
}

// rawMatch mirrors the JSON the model must produce.
type rawMatch struct {
	RU      int    `json:"ru"`
	CN      *int   `json:"cn"`
	Quality string `json:"quality"`
	Cut     bool   `json:"cut"`
	Note    string `json:"note"`
}

// parseAlignResponse validates the model's answer against the batch it was
// asked about. Anything unexpected is an error — the caller must never store a
// mapping the model did not actually produce.
func parseAlignResponse(content string, batch []Item) ([]Match, error) {
	body := unwrapJSON(content)
	if body == "" {
		return nil, fmt.Errorf("empty answer")
	}

	var raws []rawMatch
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raws); err != nil {
		return nil, fmt.Errorf("answer is not the expected JSON array: %w", err)
	}

	byNumber := make(map[int]Item, len(batch))
	for _, it := range batch {
		byNumber[it.Number] = it
	}

	seen := make(map[int]bool, len(raws))
	matches := make([]Match, 0, len(raws))
	for _, raw := range raws {
		item, ok := byNumber[raw.RU]
		if !ok {
			return nil, fmt.Errorf("answer contains chapter ru=%d, which was not part of the request", raw.RU)
		}
		if seen[raw.RU] {
			return nil, fmt.Errorf("answer contains chapter ru=%d twice", raw.RU)
		}
		seen[raw.RU] = true

		if raw.Quality != QualityOK && raw.Quality != QualitySuspicious {
			return nil, fmt.Errorf("chapter ru=%d: quality must be %q or %q, got %q", raw.RU, QualityOK, QualitySuspicious, raw.Quality)
		}

		m := Match{RU: raw.RU, Quality: raw.Quality, Cut: raw.Cut, Note: strings.TrimSpace(raw.Note)}
		if raw.CN != nil {
			valid := false
			for _, c := range item.Candidates {
				if c.Ordinal == *raw.CN {
					valid = true
					break
				}
			}
			if !valid {
				return nil, fmt.Errorf("chapter ru=%d: cn=%d is not one of the candidates offered", raw.RU, *raw.CN)
			}
			m.CN = *raw.CN
		}

		matches = append(matches, m)
	}

	if len(seen) != len(batch) {
		var missing []string
		for _, it := range batch {
			if !seen[it.Number] {
				missing = append(missing, fmt.Sprintf("%d", it.Number))
			}
		}
		return nil, fmt.Errorf("answer misses chapter(s) %s", strings.Join(missing, ", "))
	}

	return matches, nil
}

// unwrapJSON removes a ```json fence around the answer. That is formatting
// noise, not content — anything else is left untouched so a malformed answer
// fails loudly.
func unwrapJSON(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		// drop the language tag line ("json")
		if tag := strings.TrimSpace(s[:i]); tag == "" || !strings.ContainsAny(tag, "[{") {
			s = s[i+1:]
		}
	}
	if i := strings.LastIndex(s, "```"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// cutCheckPrompt asks about exactly one pair of endings. It is the per-chapter
// safety net of the import job: the aligner's verdict is made on the preview's
// snapshot, but the job fetches the chapter again later, possibly with cookies
// that have expired in between.
const cutCheckPrompt = `Ты проверяешь, не оборвался ли текст перевода главы веб-новеллы.

Сайт перевода отдаёт главу целиком только авторизованному пользователю. Если сессия не принята,
сайт молча возвращает УРЕЗАННУЮ главу: текст обрывается на середине, без всякого предупреждения.

Тебе дают КОНЕЦ главы перевода и КОНЕЦ той же главы оригинала.
- "cut": true — перевод обрывается раньше: события конца оригинала в переводе отсутствуют.
- "cut": false — перевод доходит до того же места, что и оригинал.
Разница в формулировках, порядке слов и длине предложений — это НЕ обрыв. Сомневаешься — "cut": false.

Ответ — СТРОГО валидный JSON-объект, без markdown и пояснений:
{"cut":false,"note":""}
"note" — одна короткая строка, только когда "cut": true.`

type rawCutVerdict struct {
	Cut  bool   `json:"cut"`
	Note string `json:"note"`
}

// CheckCut compares the ending of a translated chapter with the ending of its
// original chapter in one small call. It answers only "is the translation cut",
// never "is the translation good".
func CheckCut(ctx context.Context, llm llmclient.Client, maxOutputTokens int, ruClosing, cnClosing string) (bool, string, error) {
	if llm == nil {
		return false, "", fmt.Errorf("aligner: no LLM client")
	}
	// No fallback: the limit comes from the endpoint row (§3.7, B-46).
	if maxOutputTokens <= 0 {
		return false, "", fmt.Errorf("aligner: cut check: max_output_tokens is required (set it on the endpoint)")
	}
	if strings.TrimSpace(ruClosing) == "" {
		return false, "", fmt.Errorf("aligner: the translated chapter has no closing text to check")
	}
	if strings.TrimSpace(cnClosing) == "" {
		return false, "", fmt.Errorf("aligner: the original chapter has no closing text to compare with")
	}

	user := fmt.Sprintf("КОНЕЦ ГЛАВЫ ПЕРЕВОДА:\n%s\n\nКОНЕЦ ГЛАВЫ ОРИГИНАЛА:\n%s\n", ruClosing, cnClosing)

	resp, err := llm.Complete(ctx, &llmclient.Request{
		Instructions: cutCheckPrompt,
		Input: []llmclient.Item{
			llmclient.UserItem(user),
		},
		MaxOutputTokens: maxOutputTokens,
	})
	if err != nil {
		return false, "", fmt.Errorf("aligner: cut check: %w", err)
	}
	if resp.Truncated {
		return false, "", fmt.Errorf(
			"aligner: cut check: the answer hit max_output_tokens (%d) — raise the endpoint's max_output_tokens", maxOutputTokens)
	}

	body := unwrapJSON(resp.Text)
	if body == "" {
		return false, "", fmt.Errorf("aligner: cut check: empty answer")
	}

	var raw rawCutVerdict
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return false, "", fmt.Errorf("aligner: cut check: answer is not the expected JSON object: %w", err)
	}

	return raw.Cut, strings.TrimSpace(raw.Note), nil
}
