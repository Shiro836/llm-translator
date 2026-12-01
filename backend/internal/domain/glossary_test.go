package domain

import (
	"strings"
	"testing"
)

// §3.18: a declension is exactly six case forms in the fixed И-Р-Д-В-Т-П
// order, none empty, none carrying source-language characters. The index
// order is what published chapters store as Chunk.FormIndex, so it is part of
// the data format, not a convention.
func TestDeclensionValidate(t *testing.T) {
	full := Declension{"Линь Фэн", "Линь Фэна", "Линь Фэну", "Линь Фэна", "Линь Фэном", "Линь Фэне"}

	if err := full.Validate(); err != nil {
		t.Fatalf("valid declension rejected: %v", err)
	}

	cases := []struct {
		name string
		in   Declension
		want string // substring the error must name
	}{
		{"five forms", full[:5], "5"},
		{"seven forms", append(append(Declension{}, full...), "Линь Фэне"), "7"},
		{"empty element", Declension{"Линь Фэн", "", "Линь Фэну", "Линь Фэна", "Линь Фэном", "Линь Фэне"}, "gen"},
		{"whitespace element", Declension{"Линь Фэн", "Линь Фэна", "  ", "Линь Фэна", "Линь Фэном", "Линь Фэне"}, "dat"},
		{"cjk element", Declension{"Линь Фэн", "Линь Фэна", "Линь Фэну", "林峰", "Линь Фэном", "Линь Фэне"}, "acc"},
		{"nil", nil, "0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.in.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want an error naming %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Validate() = %q, want it to name %q", err, c.want)
			}
		})
	}
}

func TestCaseTables(t *testing.T) {
	if CaseCount != 6 {
		t.Fatalf("CaseCount = %d, want 6", CaseCount)
	}
	if len(CaseNames) != CaseCount || len(CaseLabels) != CaseCount {
		t.Fatalf("CaseNames/CaseLabels must have %d entries", CaseCount)
	}
	// The index order is fixed forever — chunks in published chapters point at it.
	wantNames := []string{"nom", "gen", "dat", "acc", "ins", "pre"}
	wantLabels := []string{"И", "Р", "Д", "В", "Т", "П"}
	for i := range wantNames {
		if CaseNames[i] != wantNames[i] {
			t.Errorf("CaseNames[%d] = %q, want %q", i, CaseNames[i], wantNames[i])
		}
		if CaseLabels[i] != wantLabels[i] {
			t.Errorf("CaseLabels[%d] = %q, want %q", i, CaseLabels[i], wantLabels[i])
		}
	}
	if CaseNom != 0 || CaseGen != 1 || CaseDat != 2 || CaseAcc != 3 || CaseIns != 4 || CasePre != 5 {
		t.Errorf("case indices moved: %d %d %d %d %d %d", CaseNom, CaseGen, CaseDat, CaseAcc, CaseIns, CasePre)
	}
	if c, ok := CaseByName("ins"); !ok || c != CaseIns {
		t.Errorf(`CaseByName("ins") = %d, %v`, c, ok)
	}
	if _, ok := CaseByName("vocative"); ok {
		t.Error(`CaseByName("vocative") accepted an unknown case`)
	}
}

// The number of an entry is DERIVED from which declensions are set — there is
// no separate column that could disagree with the forms.
func TestEntryNumber(t *testing.T) {
	sg := Declension{"Линь Фэн", "Линь Фэна", "Линь Фэну", "Линь Фэна", "Линь Фэном", "Линь Фэне"}
	pl := Declension{"Линь Фэны", "Линь Фэнов", "Линь Фэнам", "Линь Фэнов", "Линь Фэнами", "Линь Фэнах"}

	cases := []struct {
		name string
		e    GlossaryEntry
		want Number
	}{
		{"singular only", GlossaryEntry{Singular: sg}, NumberSg},
		{"both", GlossaryEntry{Singular: sg, Plural: pl}, NumberSgPl},
		{"plural only", GlossaryEntry{Plural: pl}, NumberPl},
		{"neither", GlossaryEntry{}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.e.Number(); got != c.want {
				t.Fatalf("Number() = %q, want %q", got, c.want)
			}
		})
	}

	// FormsFor picks the declension a chunk reference addresses.
	e := GlossaryEntry{Singular: sg, Plural: pl}
	if got := e.FormsFor(false); got[CaseGen] != "Линь Фэна" {
		t.Errorf("FormsFor(false) = %v", got)
	}
	if got := e.FormsFor(true); got[CaseGen] != "Линь Фэнов" {
		t.Errorf("FormsFor(true) = %v", got)
	}
	plOnly := GlossaryEntry{Plural: pl}
	if got := plOnly.FormsFor(false); got != nil {
		t.Errorf("FormsFor(false) on a plural-only entry = %v, want nil", got)
	}
}

func TestEntryValidateForms(t *testing.T) {
	sg := Declension{"Линь Фэн", "Линь Фэна", "Линь Фэну", "Линь Фэна", "Линь Фэном", "Линь Фэне"}
	pl := Declension{"Небесные Врата", "Небесных Врат", "Небесным Вратам", "Небесные Врата", "Небесными Вратами", "Небесных Вратах"}

	if err := (&GlossaryEntry{TermTranslated: "Линь Фэн", Singular: sg}).ValidateForms(); err != nil {
		t.Fatalf("valid singular-only entry rejected: %v", err)
	}
	// A plural-only entry is valid, and term_translated is its plural nominative.
	if err := (&GlossaryEntry{TermTranslated: "Небесные Врата", Plural: pl}).ValidateForms(); err != nil {
		t.Fatalf("valid plural-only entry rejected: %v", err)
	}
	if err := (&GlossaryEntry{TermTranslated: " Линь Фэн ", Singular: sg}).ValidateForms(); err != nil {
		t.Fatalf("term_translated compared without trimming: %v", err)
	}

	// Neither declension set.
	err := (&GlossaryEntry{TermTranslated: "Линь Фэн"}).ValidateForms()
	if err == nil {
		t.Fatal("entry with no declension accepted")
	}

	// term_translated must equal the nominative of the leading number, and the
	// error must name both strings.
	err = (&GlossaryEntry{TermTranslated: "Линь Фэну", Singular: sg}).ValidateForms()
	if err == nil {
		t.Fatal("nominative mismatch accepted")
	}
	for _, want := range []string{"term_translated", `"Линь Фэну"`, "singular.nom", `"Линь Фэн"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("mismatch error = %q, want it to contain %q", err, want)
		}
	}
	err = (&GlossaryEntry{TermTranslated: "Врата", Plural: pl}).ValidateForms()
	if err == nil || !strings.Contains(err.Error(), "plural.nom") {
		t.Errorf("plural-only mismatch error = %v, want it to name plural.nom", err)
	}

	// A broken declension is reported with the block it belongs to.
	err = (&GlossaryEntry{TermTranslated: "Линь Фэн", Singular: sg, Plural: Declension{"a", "b", "c"}}).ValidateForms()
	if err == nil || !strings.Contains(err.Error(), "plural") {
		t.Errorf("short plural accepted or misreported: %v", err)
	}

	// The same rules hold for the create params and the staged patch.
	if err := (&CreateGlossaryEntryParams{TermTranslated: "Линь Фэн", Singular: sg}).ValidateForms(); err != nil {
		t.Errorf("CreateGlossaryEntryParams.ValidateForms: %v", err)
	}
	if err := (&CreateGlossaryEntryParams{TermTranslated: "Линь Фэн"}).ValidateForms(); err == nil {
		t.Error("CreateGlossaryEntryParams with no declension accepted")
	}
	if err := (&GlossaryEntryPatch{TermTranslated: "Линь Фэн", Singular: sg}).ValidateForms(); err != nil {
		t.Errorf("GlossaryEntryPatch.ValidateForms: %v", err)
	}
	if err := (&GlossaryEntryPatch{TermTranslated: "нет", Singular: sg}).ValidateForms(); err == nil {
		t.Error("GlossaryEntryPatch with a nominative mismatch accepted")
	}
}
