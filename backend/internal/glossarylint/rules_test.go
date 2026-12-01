package glossarylint

import "testing"

func TestIsArabicDigitsOnly(t *testing.T) {
	yes := []string{"1261", "2000", "19-20", "１２３", " 42 "}
	no := []string{"", "壬95院", "19号魔窟", "一千二百", "九阳神功", "三千大道", "1500道主宰威权"}
	for _, s := range yes {
		if !IsArabicDigitsOnly(s) {
			t.Errorf("IsArabicDigitsOnly(%q) = false, want true", s)
		}
	}
	for _, s := range no {
		if IsArabicDigitsOnly(s) {
			t.Errorf("IsArabicDigitsOnly(%q) = true, want false", s)
		}
	}
}

func TestHasDigits(t *testing.T) {
	yes := []string{"壬95院", "19号魔窟", "1500道主宰威权", "Ｇ９"}
	no := []string{"九阳神功", "七星剑", "三千大道", "淬体九重", "林峰"}
	for _, s := range yes {
		if !HasDigits(s) {
			t.Errorf("HasDigits(%q) = false, want true", s)
		}
	}
	for _, s := range no {
		if HasDigits(s) {
			t.Errorf("HasDigits(%q) = true, want false", s)
		}
	}
}

func TestStripDigits(t *testing.T) {
	tests := map[string]string{
		"壬95院":      "壬院",
		"19号魔窟":     "魔窟",
		"1500道主宰威权": "道主宰威权",
	}
	for in, want := range tests {
		if got := StripDigits(in); got != want {
			t.Errorf("StripDigits(%q) = %q, want %q", in, got, want)
		}
	}
}

// The level rule must catch graded levels and must NOT catch proper nouns that
// merely contain a numeral — 七星剑, 九阳神功, 三千大道 are real names.
func TestLevelComposition(t *testing.T) {
	levels := map[string]string{ // original → expected base
		"淬体三重":  "淬体",
		"淬体十三重": "淬体",
		"五品资质":  "资质",
		"一品资质":  "资质",
		"九阶":    "",
		"三重":    "",
		"9重":    "",
	}
	for in, wantBase := range levels {
		base, level, ok := LevelComposition(in)
		if !ok {
			t.Errorf("LevelComposition(%q): ok = false, want true", in)
			continue
		}
		if base != wantBase {
			t.Errorf("LevelComposition(%q) base = %q, want %q (level %q)", in, base, wantBase, level)
		}
	}
	names := []string{"九阳神功", "七星剑", "三千大道", "十二地支", "九幽", "林峰", "天武宗", "重剑"}
	for _, s := range names {
		if base, level, ok := LevelComposition(s); ok {
			t.Errorf("LevelComposition(%q) = (%q,%q,true), want false — legit proper noun", s, base, level)
		}
	}
}

func TestIsLongCompositional(t *testing.T) {
	if !IsLongCompositional("天府内力凝练法") { // 7 CJK
		t.Error("天府内力凝练法 should be long")
	}
	if !IsLongCompositional("大五行颠倒阴阳幻阵") {
		t.Error("大五行颠倒阴阳幻阵 should be long")
	}
	if IsLongCompositional("九阳神功") {
		t.Error("九阳神功 (4 CJK) should not be long")
	}
}

func TestContextKindOf(t *testing.T) {
	tests := []struct {
		context string
		want    ContextKind
	}{
		{"", ContextEmpty},
		{"-", ContextEmpty},
		{"Главный герой, ученик Небесного Ордена", ContextTarget},
		{"Главный герой (林峰)", ContextCJK},
		{"Main character of the novel", ContextOther},
	}
	for _, tt := range tests {
		if got := ContextKindOf(tt.context, "ru"); got != tt.want {
			t.Errorf("ContextKindOf(%q, ru) = %q, want %q", tt.context, got, tt.want)
		}
	}
}

func TestIsNumericOnly(t *testing.T) {
	if !IsNumericOnly("一千二百") {
		t.Error("一千二百 is numeric-only")
	}
	if IsNumericOnly("三千大道") {
		t.Error("三千大道 is not numeric-only")
	}
}
