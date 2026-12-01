package fetcher

import (
	"os"
	"strings"
	"testing"
)

// Fixtures recorded 2026-08-18 for 家族修仙：我以子嗣登仙 (ixdzs8 book 569262):
// search.html and book.html over plain HTTP, chapter.html as rendered by the
// headless browser (plain HTTP answers a JS challenge stub for chapter pages).

func TestIxdzs8ParseSearch(t *testing.T) {
	books := parseIxdzs8Search(loadDoc(t, "ixdzs8/search.html"))
	if len(books) != 1 {
		t.Fatalf("books = %d, want 1: %+v", len(books), books)
	}
	b := books[0]
	if b.BookID != "569262" || b.Title != "家族修仙：我以子嗣登仙" {
		t.Errorf("book = %+v", b)
	}
	if !strings.HasPrefix(b.CoverURL, "https://") {
		t.Errorf("cover = %q, want absolute", b.CoverURL)
	}
}

func TestIxdzs8ParseBookMeta(t *testing.T) {
	m, bid := parseIxdzs8Book(loadDoc(t, "ixdzs8/book.html"), "569262")
	if bid != "569262" {
		t.Errorf("bid = %q", bid)
	}
	if m.Title != "家族修仙：我以子嗣登仙" || m.Author != "勤劳的大蜜蜂" {
		t.Errorf("meta = %+v", m)
	}
	if !strings.Contains(m.Description, "陈景安") {
		t.Errorf("description = %q", m.Description)
	}
	if !strings.HasPrefix(m.CoverURL, "https://") {
		t.Errorf("cover = %q", m.CoverURL)
	}
}

// The chapter text must be the same text the shuhaige-based e2e fixture holds
// (chapter 20 of the same book), paragraph for paragraph — ixdzs8 replaces
// shuhaige as the source for this book, so the two must agree.
func TestIxdzs8ParseChapterMatchesShuhaigeFixture(t *testing.T) {
	ch, err := (&Ixdzs8{}).parseChapterDoc(loadDoc(t, "ixdzs8/chapter.html"), "https://ixdzs8.com/read/569262/p20.html")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Title != "第20章 二阶传承，祖训约定" {
		t.Errorf("title = %q", ch.Title)
	}
	raw, err := os.ReadFile("../../testdata/e2e/fcia/cn/020.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := nonEmptyLines(string(raw))
	got := nonEmptyLines(ch.Title + "\n" + ch.Content)
	if len(got) != len(want) {
		t.Fatalf("paragraphs = %d, want %d (fixture)", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("paragraph %d differs:\n got %q\nwant %q", i, got[i], want[i])
		}
	}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
