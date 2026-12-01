package translator

import (
	"strings"
	"testing"
)

// Every prompt that can call propose_glossary_entry must carry the glossary
// hygiene contract (§3.11) — the rules the old glossary violated 6043 times.
// A rendered prompt is what the model actually sees, so the assertions run
// against the rendered text, not the template.
func renderedPrompts(t *testing.T) map[string]string {
	t.Helper()
	agent, err := SystemPromptForFlow(FlowAgent, "zh", "ru")
	if err != nil {
		t.Fatalf("agent prompt: %v", err)
	}
	prep, err := SystemPromptForFlow(FlowHybrid, "zh", "ru")
	if err != nil {
		t.Fatalf("glossary prep prompt: %v", err)
	}
	populate, err := PromptForMode(ModePopulate, "zh", "ru")
	if err != nil {
		t.Fatalf("populate prompt: %v", err)
	}
	refactor, err := PromptForMode(ModeRefactor, "zh", "ru")
	if err != nil {
		t.Fatalf("refactor prompt: %v", err)
	}
	return map[string]string{
		"agent": agent, "glossary_prep": prep, "populate": populate, "refactor": refactor,
	}
}

func TestPrompts_CarryGlossaryHygieneRules(t *testing.T) {
	// One phrase per rule class, taken from the evidence in the old glossary.
	want := []string{
		"## Глоссарий: что регистрировать / что НЕ регистрировать",
		"淬体三重",              // levels are not entries
		"淬体 → Закалка Тела", // the base realm is
		"五品资质",              // graded attribute
		"19号魔窟",             // enumeration
		"壬95院",              // enumeration
		"九阳神功",              // numerals inside a real name
		"七星剑",
		"三千大道",
		"天府内力凝练法", // long composition
		"## Один референт — одна запись",
		"небесный владыка",
		"## Поле context (обязательный формат)",
		"не длиннее 100 символов",
		"без иероглифов и без английского",
		"NEEDS CONFIRMATION",
		"confirm=true",
		"search_glossary ДВАЖДЫ: по оригиналу И по предполагаемому переводу",
		// category definitions
		"rank — царства культивации",
		"creature — виды существ",
	}
	for name, prompt := range renderedPrompts(t) {
		for _, w := range want {
			if !strings.Contains(prompt, w) {
				t.Errorf("%s prompt is missing %q", name, w)
			}
		}
	}
}

// The placeholders must be fully expanded — a leaked {{...}} would be shipped
// to the model verbatim.
func TestPrompts_NoUnexpandedPlaceholders(t *testing.T) {
	for name, prompt := range renderedPrompts(t) {
		if strings.Contains(prompt, "{{") {
			t.Errorf("%s prompt has an unexpanded placeholder: %q", name, prompt[strings.Index(prompt, "{{"):min(len(prompt), strings.Index(prompt, "{{")+40)])
		}
		if !strings.Contains(prompt, "Russian") {
			t.Errorf("%s prompt does not mention the target language", name)
		}
	}
}

// The context standard names the target language of the book, not a hard-coded one.
func TestPrompts_ContextStandardUsesTargetLanguage(t *testing.T) {
	p, err := PromptForMode(ModePopulate, "zh", "en")
	if err != nil {
		t.Fatalf("populate prompt: %v", err)
	}
	if !strings.Contains(p, "Одно короткое предложение на English") {
		t.Errorf("context standard does not name the target language:\n%s", p[strings.Index(p, "## Поле context"):])
	}
}

// B-47: a model can publish a SUMMARY instead of a translation. The first line
// of defence is the prompt — every prompt that produces chapter prose must
// forbid summarising explicitly and name the expected volume. The hybrid-prep
// prompt is deliberately NOT covered: in the hybrid flow the agent never writes
// prose, the Qwen-MT endpoint does the translation.
func TestPrompts_ForbidSummaries(t *testing.T) {
	want := []string{
		"НЕ пересказ",
		"КАЖДОЕ предложение",
		"2.5–3.5",
	}
	rendered := renderedPrompts(t)
	for _, name := range []string{"agent", "refactor"} {
		prompt, ok := rendered[name]
		if !ok {
			t.Fatalf("no rendered %s prompt", name)
		}
		for _, w := range want {
			if !strings.Contains(prompt, w) {
				t.Errorf("%s prompt is missing the anti-summary rule %q", name, w)
			}
		}
	}
}

// §3.18: the forms contract lives in ONE section spliced into every prompt
// that can call propose_glossary_entry / update_glossary_entry — including the
// refactor prompt, which used to have no forms section at all although it
// writes to the glossary too. Each prompt must carry the number policy and all
// three worked examples.
func TestPrompts_CarryGlossaryFormsContract(t *testing.T) {
	want := []string{
		"## Формат записей глоссария (обязательный)",
		"number: sg | sg_pl | pl",
		`"nom" (И, именительный)`,
		`"pre" (П, предложный)`,
		"term_translated ДОЛЖЕН совпадать с singular.nom",
		// the three worked examples, one per number
		`"number": "sg"`,
		`"number": "sg_pl"`,
		`"number": "pl"`,
		`"singular": {"nom": "Линь Фэн", "gen": "Линь Фэна"`,
		`"plural": {"nom": "Огненные Львы"`,
		"四大仙族",
		"Четыре великих бессмертных клана",
		"天门",
		"Небесные Врата",
		// the counter-examples
		`НЕПРАВИЛЬНО: "singular": ["Линь Фэн", "Линь Фэна"]`,
		"(term_translated ≠ singular.nom)",
		`НЕПРАВИЛЬНО: "category": "character", "number": "sg_pl"`,
	}
	for name, prompt := range renderedPrompts(t) {
		for _, w := range want {
			if !strings.Contains(prompt, w) {
				t.Errorf("%s prompt is missing the forms rule %q", name, w)
			}
		}
		// The pre-§3.18 free-array wording must be gone everywhere.
		for _, gone := range []string{"forms_plural", `"forms": [`, "массив форм"} {
			if strings.Contains(prompt, gone) {
				t.Errorf("%s prompt still carries the old free-array forms wording %q", name, gone)
			}
		}
	}
}

// The tag rules must describe the labelled rendering the tools now produce
// (sg{0И:…}), in both prompts that publish chapters, and in the annotation
// prompt used by the hybrid flow.
func TestPrompts_TagRulesUseCaseLabels(t *testing.T) {
	rendered := renderedPrompts(t)
	for _, name := range []string{"agent", "refactor"} {
		prompt := rendered[name]
		for _, w := range []string{"sg{0И:…, 1Р:…, 2Д:…, 3В:…, 4Т:…, 5П:…}", "pl{p0И:…, p1Р:…}", "0И 1Р 2Д 3В 4Т 5П"} {
			if !strings.Contains(prompt, w) {
				t.Errorf("%s prompt is missing the tag rule %q", name, w)
			}
		}
		if strings.Contains(prompt, "sg: {0:") || strings.Contains(prompt, "pl: {p0:") {
			t.Errorf("%s prompt still shows the unlabelled form rendering", name)
		}
	}
	ann := RenderAnnotationPrompt("[G1] 林峰 → Линь Фэн sg{0И:Линь Фэн}", "текст")
	for _, w := range []string{"0И (именительный)", "p0И, p1Р", "4Т:Чжан Вэем", "p1Р:Огненных Львов", "sg{…}", "pl{…}"} {
		if !strings.Contains(ann, w) {
			t.Errorf("annotation prompt is missing %q", w)
		}
	}
}
