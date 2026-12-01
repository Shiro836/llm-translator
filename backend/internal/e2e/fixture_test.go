package e2e

import (
	"bytes"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/importer"
)

// A broken fixture must fail here, in a cheap unit test, and not in the
// money-spending e2e run.
// Every fixture under testdata/e2e is checked, whatever E2E_FIXTURE says.
func TestFixtureLoads(t *testing.T) {
	expect := map[string]struct {
		title, author, bookID string
		ru                    int
	}{
		"mga":  {"修罗武神", "善良的蜜蜂", "58049", 10},
		"fcia": {"家族修仙：我以子嗣登仙", "勤劳的大蜜蜂", "341836", 20},
	}
	for name, want := range expect {
		t.Run(name, func(t *testing.T) {
			t.Setenv("E2E_FIXTURE", name)
			checkFixture(t, want.title, want.author, want.bookID, want.ru)
		})
	}
}

func checkFixture(t *testing.T, wantTitle, wantAuthor, wantBookID string, wantRU int) {
	t.Helper()
	cn, err := LoadCN()
	if err != nil {
		t.Fatalf("load cn fixture: %v", err)
	}
	if cn.Title != wantTitle {
		t.Errorf("cn title = %q", cn.Title)
	}
	if cn.Author != wantAuthor {
		t.Errorf("cn author = %q", cn.Author)
	}
	if cn.SourceLang != "zh" || cn.Site != "shuhaige" || cn.BookID != wantBookID {
		t.Errorf("cn book.json = %+v", struct{ Lang, Site, ID string }{cn.SourceLang, cn.Site, cn.BookID})
	}
	if len(cn.Chapters) != 20 {
		t.Fatalf("cn fixture has %d chapters, want 20", len(cn.Chapters))
	}
	for _, c := range cn.Chapters {
		if len([]rune(c.Text)) < 1000 {
			t.Errorf("cn chapter %d is only %d runes long — truncated fetch?", c.Ordinal, len([]rune(c.Text)))
		}
		if strings.Contains(c.Text, "shuhaige") || strings.Contains(c.Text, "本小章还未完") {
			t.Errorf("cn chapter %d still carries site noise", c.Ordinal)
		}
	}

	ru, err := LoadRU()
	if err != nil {
		t.Fatalf("load ru fixture: %v", err)
	}
	if len(ru) != wantRU {
		t.Fatalf("ru fixture has %d chapters, want %d", len(ru), wantRU)
	}
	for _, c := range ru {
		if len([]rune(c.Text)) < 1000 {
			t.Errorf("ru chapter %d is only %d runes long", c.Ordinal, len([]rune(c.Text)))
		}
	}

	if err := CheckAlignment(cn, ru); err != nil {
		t.Fatalf("fixture alignment: %v", err)
	}
}

// The import path is fed a zip built from the RU text files at test time.
func TestZipRURoundTripsThroughImporter(t *testing.T) {
	ru, err := LoadRU()
	if err != nil {
		t.Fatalf("load ru fixture: %v", err)
	}
	blob, err := ZipRU(ru)
	if err != nil {
		t.Fatalf("build zip: %v", err)
	}

	parsed, err := importer.ParseZip(bytes.NewReader(blob), int64(len(blob)), importer.Options{FirstLineIsTitle: true})
	if err != nil {
		t.Fatalf("parse zip: %v", err)
	}
	if len(parsed) != len(ru) {
		t.Fatalf("parsed %d chapters, want %d", len(parsed), len(ru))
	}
	for i, c := range parsed {
		if c.Number != ru[i].Ordinal {
			t.Errorf("chapter %d parsed as number %d", ru[i].Ordinal, c.Number)
		}
		if c.Title != ru[i].Title {
			t.Errorf("chapter %d title = %q, want %q", c.Number, c.Title, ru[i].Title)
		}
		if !strings.HasPrefix(c.Text, strings.SplitN(ru[i].Text, "\n", 2)[0]) {
			t.Errorf("chapter %d text does not start with the fixture text", c.Number)
		}
	}
}
