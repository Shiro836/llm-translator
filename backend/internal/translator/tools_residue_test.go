package translator

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// B-72: the "near …" snippet must be sliced at rune boundaries — a byte-sliced
// window cuts a Cyrillic letter in half and feeds the model mojibake, which it
// then faithfully reproduces instead of fixing the tag.
func TestTagResidueSnippetIsValidUTF8(t *testing.T) {
	e := &ToolExecutor{}
	// A stray '<' surrounded by Cyrillic so that i±20 bytes lands mid-rune.
	msg := e.tagResidue("режим культивации <неправильный тег внутри текста главы")
	if msg == "" {
		t.Fatal("expected a residue report for a stray '<'")
	}
	if !utf8.ValidString(msg) {
		t.Fatalf("residue message is not valid UTF-8 (byte-sliced snippet): %q", msg)
	}
	// A half-cut rune survives %q as a \x escape (the log showed
	// `near "\x83льтивации …"`); the snippet must start on a rune boundary.
	if strings.Contains(msg, `\x`) {
		t.Fatalf("residue snippet cut a rune in half: %s", msg)
	}
}
