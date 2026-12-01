package aligner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/llmclient"
)

// fakeLLM answers each call with the next canned response and records the
// requests it was given.
type fakeLLM struct {
	responses []string
	err       error
	truncated bool
	calls     []*llmclient.Request
}

func (f *fakeLLM) Complete(_ context.Context, req *llmclient.Request) (*llmclient.Response, error) {
	f.calls = append(f.calls, req)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.calls) > len(f.responses) {
		return nil, fmt.Errorf("fakeLLM: unexpected call %d", len(f.calls))
	}
	return &llmclient.Response{Text: f.responses[len(f.calls)-1], Truncated: f.truncated}, nil
}

// testMaxTokens stands in for the endpoint's max_output_tokens (§3.7): the
// aligner has no default any more, every call must carry the endpoint's limit.
const testMaxTokens = 4096

func items(numbers ...int) []Item {
	out := make([]Item, 0, len(numbers))
	for _, n := range numbers {
		out = append(out, Item{
			Number:  n,
			Title:   fmt.Sprintf("Глава %d. Название", n),
			Opening: fmt.Sprintf("Первые предложения главы %d.", n),
			Closing: fmt.Sprintf("Последние предложения главы %d.", n),
			Candidates: []Candidate{
				{Ordinal: n - 1, Title: fmt.Sprintf("第%d章", n-1), Opening: "开头文本。", Closing: "结尾文本。"},
				{Ordinal: n, Title: fmt.Sprintf("第%d章", n), Opening: "开头文本。", Closing: "结尾文本。"},
				{Ordinal: n + 1, Title: fmt.Sprintf("第%d章", n+1), Opening: "开头文本。", Closing: "结尾文本。"},
			},
		})
	}
	return out
}

func TestAlignRoundTrip(t *testing.T) {
	llm := &fakeLLM{responses: []string{
		`[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""},
		  {"ru":2,"cn":3,"quality":"suspicious","cut":false,"note":"в переводе объединены две главы"}]`,
	}}

	res, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(1, 2)})
	if err != nil {
		t.Fatalf("Align: %v", err)
	}
	if len(llm.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(llm.calls))
	}

	m1, ok := res.Matches[1]
	if !ok {
		t.Fatal("no match for ru 1")
	}
	if m1.CN != 1 || m1.Quality != QualityOK || m1.Cut || m1.Note != "" {
		t.Errorf("match(1) = %+v", m1)
	}
	m2 := res.Matches[2]
	if m2.CN != 3 || m2.Quality != QualitySuspicious {
		t.Errorf("match(2) = %+v", m2)
	}
	if !strings.Contains(m2.Note, "объединены") {
		t.Errorf("note lost: %q", m2.Note)
	}

	// The prompt must carry the RU openings and the candidate ordinals.
	user := itemText(t, llm.calls[0].Input[len(llm.calls[0].Input)-1])
	for _, want := range []string{"Первые предложения главы 1.", "Последние предложения главы 1.", "结尾文本。", "第1章", "ru", "cn"} {
		if !strings.Contains(user, want) {
			t.Errorf("user message misses %q:\n%s", want, user)
		}
	}
	if llm.calls[0].Instructions == "" {
		t.Error("the system prompt must be sent as Request.Instructions")
	}
}

func TestAlignNullMeansNoMatch(t *testing.T) {
	llm := &fakeLLM{responses: []string{
		`[{"ru":7,"cn":null,"quality":"suspicious","cut":false,"note":"нет соответствия среди кандидатов"}]`,
	}}

	res, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(7)})
	if err != nil {
		t.Fatalf("Align: %v", err)
	}
	m := res.Matches[7]
	if m.CN != 0 {
		t.Errorf("CN = %d, want 0 (no match)", m.CN)
	}
	if m.Matched() {
		t.Error("Matched() = true for a null cn")
	}
	if m.Quality != QualitySuspicious {
		t.Errorf("Quality = %q", m.Quality)
	}
}

func TestAlignBatchesRequests(t *testing.T) {
	nums := make([]int, 0, 60)
	for n := 1; n <= 60; n++ {
		nums = append(nums, n)
	}
	// 60 items, batch size 25 → 25 + 25 + 10.
	resp := func(from, to int) string {
		var b strings.Builder
		b.WriteString("[")
		for n := from; n <= to; n++ {
			if n > from {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"ru":%d,"cn":%d,"quality":"ok","cut":false,"note":""}`, n, n)
		}
		b.WriteString("]")
		return b.String()
	}
	llm := &fakeLLM{responses: []string{resp(1, 25), resp(26, 50), resp(51, 60)}}

	res, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(nums...), BatchSize: 25})
	if err != nil {
		t.Fatalf("Align: %v", err)
	}
	if len(llm.calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(llm.calls))
	}
	if len(res.Matches) != 60 {
		t.Fatalf("matches = %d, want 60", len(res.Matches))
	}
	if !strings.Contains(itemText(t, llm.calls[2].Input[0]), "Глава 51.") {
		t.Error("third batch does not start at chapter 51")
	}
	if strings.Contains(itemText(t, llm.calls[0].Input[0]), "Глава 26.") {
		t.Error("first batch leaked an item of the second batch")
	}
}

func TestAlignRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{
		"not json at all",
		`{"ru":1,"cn":1}`, // object, not an array
		`[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""}`,     // truncated
		`[{"ru":1,"cn":1,"quality":"maybe","cut":false,"note":""}]`, // unknown quality
		`[{"ru":1,"cn":99,"quality":"ok","cut":false,"note":""}]`,   // cn not among the candidates
		`[{"ru":42,"cn":1,"quality":"ok","cut":false,"note":""}]`,   // unknown ru
		`[]`, // nothing answered
		`[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""},
		  {"ru":1,"cn":2,"quality":"ok","cut":false,"note":""}]`, // duplicate ru
	} {
		llm := &fakeLLM{responses: []string{body}}
		if _, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(1)}); err == nil {
			t.Errorf("Align(%q) = nil error, want an error", body)
		}
	}
}

// A fenced ```json block is unwrapped — that is formatting, not guessing.
func TestAlignAcceptsFencedJSON(t *testing.T) {
	llm := &fakeLLM{responses: []string{"```json\n[{\"ru\":1,\"cn\":1,\"quality\":\"ok\",\"cut\":false,\"note\":\"\"}]\n```"}}
	res, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(1)})
	if err != nil {
		t.Fatalf("Align: %v", err)
	}
	if res.Matches[1].CN != 1 {
		t.Errorf("match = %+v", res.Matches[1])
	}
}

func TestAlignPropagatesLLMError(t *testing.T) {
	boom := errors.New("boom")
	llm := &fakeLLM{err: boom}
	if _, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(1)}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
}

func TestAlignValidatesRequest(t *testing.T) {
	llm := &fakeLLM{}
	if _, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens}); err == nil {
		t.Error("want an error for an empty request")
	}
	// An item without candidates cannot be aligned — the caller must not ask.
	bad := []Item{{Number: 1, Title: "Глава 1", Opening: "текст"}}
	if _, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: bad}); err == nil {
		t.Error("want an error for an item without candidates")
	}
	if len(llm.calls) != 0 {
		t.Errorf("LLM called %d times for an invalid request", len(llm.calls))
	}
}

func TestOpeningTrimsToSentences(t *testing.T) {
	long := strings.Repeat("Это предложение. ", 100)
	got := Opening(long)
	if len([]rune(got)) > maxOpeningRunes {
		t.Errorf("len = %d runes, want <= %d", len([]rune(got)), maxOpeningRunes)
	}
	if !strings.HasPrefix(got, "Это предложение.") {
		t.Errorf("got %q", got)
	}
	if strings.Contains(Opening("Первый абзац.\n\nВторой абзац."), "\n") {
		t.Error("opening keeps paragraph breaks")
	}
	if Opening("   ") != "" {
		t.Error("blank text should give an empty opening")
	}
}

// ifreedom.su is an auth wall: without a valid session the same URL returns the
// chapter silently truncated. The only way to notice is that the RU text ends
// before the original does — the aligner reports that as cut.
func TestAlignReportsCutChapters(t *testing.T) {
	llm := &fakeLLM{responses: []string{
		`[{"ru":1,"cn":1,"quality":"suspicious","cut":true,"note":"перевод обрывается на середине главы"}]`,
	}}

	res, err := Align(context.Background(), llm, AlignRequest{MaxOutputTokens: testMaxTokens, Pairs: items(1)})
	if err != nil {
		t.Fatalf("Align: %v", err)
	}
	m := res.Matches[1]
	if !m.Cut {
		t.Fatalf("Cut = false, want true: %+v", m)
	}
	if m.CN != 1 {
		t.Errorf("CN = %d — a cut chapter still belongs to its original", m.CN)
	}

	// The prompt must explain the truncation, otherwise the model cannot know
	// what "cut" means here.
	system := llm.calls[0].Instructions
	for _, want := range []string{"обрыва", "cut", "конц"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt does not mention %q", want)
		}
	}
}

func TestCheckCut(t *testing.T) {
	llm := &fakeLLM{responses: []string{`{"cut":true,"note":"перевод заканчивается раньше оригинала"}`}}

	cut, note, err := CheckCut(context.Background(), llm, testMaxTokens, "Конец перевода.", "原文的结尾。")
	if err != nil {
		t.Fatalf("CheckCut: %v", err)
	}
	if !cut {
		t.Error("cut = false, want true")
	}
	if note == "" {
		t.Error("note lost")
	}
	if len(llm.calls) != 1 {
		t.Fatalf("calls = %d, want exactly one small call", len(llm.calls))
	}
	user := itemText(t, llm.calls[0].Input[0])
	if !strings.Contains(user, "Конец перевода.") || !strings.Contains(user, "原文的结尾。") {
		t.Errorf("both closings must be in the prompt:\n%s", user)
	}
}

func TestCheckCutComplete(t *testing.T) {
	llm := &fakeLLM{responses: []string{`{"cut":false,"note":""}`}}
	cut, _, err := CheckCut(context.Background(), llm, testMaxTokens, "Конец перевода.", "原文的结尾。")
	if err != nil {
		t.Fatalf("CheckCut: %v", err)
	}
	if cut {
		t.Error("cut = true for matching closings")
	}
}

func TestCheckCutRejectsGarbage(t *testing.T) {
	for _, body := range []string{"maybe", `{"cut":"yes"}`, `[{"cut":true}]`, ""} {
		llm := &fakeLLM{responses: []string{body}}
		if _, _, err := CheckCut(context.Background(), llm, testMaxTokens, "ru", "cn"); err == nil {
			t.Errorf("CheckCut(%q) = nil error, want an error", body)
		}
	}
	// Empty input is a programming error, not something to ask the model about.
	llm := &fakeLLM{}
	if _, _, err := CheckCut(context.Background(), llm, testMaxTokens, "", "cn"); err == nil {
		t.Error("want an error for an empty RU closing")
	}
	if len(llm.calls) != 0 {
		t.Error("the model was asked about empty input")
	}
}

func TestClosingTakesTheEnd(t *testing.T) {
	long := strings.Repeat("Предложение. ", 200) + "Самый конец."
	got := Closing(long)
	if len([]rune(got)) > maxOpeningRunes {
		t.Errorf("len = %d runes, want <= %d", len([]rune(got)), maxOpeningRunes)
	}
	if !strings.HasSuffix(got, "Самый конец.") {
		t.Errorf("Closing must end at the end of the text, got %q", got)
	}
	if Closing("  ") != "" {
		t.Error("blank text should give an empty closing")
	}
	if got := Closing("Одно предложение."); got != "Одно предложение." {
		t.Errorf("short text = %q", got)
	}
}

// itemText joins the text parts of a message item.
func itemText(t *testing.T, it llmclient.Item) string {
	t.Helper()
	var m struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(it, &m); err != nil {
		t.Fatalf("history item is not JSON: %v", err)
	}
	out := ""
	for _, p := range m.Content {
		out += p.Text
	}
	return out
}

// ---- B-46: the output limit always comes from the endpoint row (§3.7) ----

// Align must refuse to run without an explicit limit — no default, no fallback.
func TestAlignRequiresMaxOutputTokens(t *testing.T) {
	llm := &fakeLLM{}
	_, err := Align(context.Background(), llm, AlignRequest{Pairs: items(1)})
	if err == nil {
		t.Fatal("want an error when max_output_tokens is missing")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error must name max_output_tokens, got %q", err)
	}
	if len(llm.calls) != 0 {
		t.Error("the model was called without an output limit")
	}
}

// The limit the caller passes is the limit the client gets, on every batch.
func TestAlignPassesMaxOutputTokens(t *testing.T) {
	llm := &fakeLLM{responses: []string{
		`[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""}]`,
		`[{"ru":2,"cn":2,"quality":"ok","cut":false,"note":""}]`,
	}}
	if _, err := Align(context.Background(), llm, AlignRequest{Pairs: items(1, 2), BatchSize: 1, MaxOutputTokens: 12345}); err != nil {
		t.Fatalf("Align: %v", err)
	}
	if len(llm.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(llm.calls))
	}
	for i, c := range llm.calls {
		if c.MaxOutputTokens != 12345 {
			t.Errorf("call %d: MaxOutputTokens = %d, want 12345", i, c.MaxOutputTokens)
		}
	}
}

// A truncated answer is a limit problem, not a model problem: say so instead of
// blaming the JSON parser.
func TestAlignRejectsTruncatedResponse(t *testing.T) {
	llm := &fakeLLM{
		responses: []string{`[{"ru":1,"cn":1,"quality":"ok","cut":false,"note":""}]`},
		truncated: true,
	}
	_, err := Align(context.Background(), llm, AlignRequest{Pairs: items(1), MaxOutputTokens: 64})
	if err == nil {
		t.Fatal("want an error for a truncated answer")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") || !strings.Contains(err.Error(), "64") {
		t.Errorf("error must name max_output_tokens and the limit, got %q", err)
	}
}

func TestCheckCutRequiresMaxOutputTokens(t *testing.T) {
	llm := &fakeLLM{}
	_, _, err := CheckCut(context.Background(), llm, 0, "ru", "cn")
	if err == nil {
		t.Fatal("want an error when max_output_tokens is missing")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error must name max_output_tokens, got %q", err)
	}
	if len(llm.calls) != 0 {
		t.Error("the model was called without an output limit")
	}
}

func TestCheckCutPassesMaxOutputTokens(t *testing.T) {
	llm := &fakeLLM{responses: []string{`{"cut":false,"note":""}`}}
	if _, _, err := CheckCut(context.Background(), llm, 777, "Конец перевода.", "原文的结尾。"); err != nil {
		t.Fatalf("CheckCut: %v", err)
	}
	if llm.calls[0].MaxOutputTokens != 777 {
		t.Errorf("MaxOutputTokens = %d, want 777", llm.calls[0].MaxOutputTokens)
	}
}

func TestCheckCutRejectsTruncatedResponse(t *testing.T) {
	llm := &fakeLLM{responses: []string{`{"cut":false,"note":""}`}, truncated: true}
	_, _, err := CheckCut(context.Background(), llm, 32, "Конец перевода.", "原文的结尾。")
	if err == nil {
		t.Fatal("want an error for a truncated answer")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") || !strings.Contains(err.Error(), "32") {
		t.Errorf("error must name max_output_tokens and the limit, got %q", err)
	}
}
