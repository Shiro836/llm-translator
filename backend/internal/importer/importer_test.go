package importer

import (
	"archive/zip"
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// buildZip writes an in-memory zip with the given name → content entries, in
// the order given (so tests can prove ordering comes from the numbers, not the
// archive order).
func buildZip(t *testing.T, entries [][2]string) ([]byte, int64) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatalf("zip create %s: %v", e[0], err)
		}
		if _, err := w.Write([]byte(e[1])); err != nil {
			t.Fatalf("zip write %s: %v", e[0], err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	b := buf.Bytes()
	return b, int64(len(b))
}

func parseZipBytes(t *testing.T, entries [][2]string, opts Options) ([]Chapter, error) {
	t.Helper()
	b, size := buildZip(t, entries)
	return ParseZip(bytes.NewReader(b), size, opts)
}

func TestParseZip(t *testing.T) {
	cases := []struct {
		name    string
		entries [][2]string
		opts    Options
		want    []Chapter
	}{
		{
			name: "orders by chapter number, not by archive order",
			entries: [][2]string{
				{"ch10.txt", "Десятая."},
				{"ch2.txt", "Вторая."},
				{"ch1.txt", "Первая."},
			},
			want: []Chapter{
				{Number: 1, Text: "Первая.", File: "ch1.txt"},
				{Number: 2, Text: "Вторая.", File: "ch2.txt"},
				{Number: 10, Text: "Десятая.", File: "ch10.txt"},
			},
		},
		{
			name: "ignores directories, non-txt files and __MACOSX",
			entries: [][2]string{
				{"book/", ""},
				{"book/cover1.jpg", "binary"},
				{"__MACOSX/book/._ch1.txt", "junk"},
				{"book/ch1.txt", "Первая."},
			},
			want: []Chapter{{Number: 1, Text: "Первая.", File: "book/ch1.txt"}},
		},
		{
			name:    "normalises CRLF, trailing spaces and blank runs",
			entries: [][2]string{{"1.txt", "\r\n\r\nПервый абзац.   \r\n\r\n\r\n\r\nВторой абзац.\t\r\n\r\n"}},
			want:    []Chapter{{Number: 1, Text: "Первый абзац.\n\nВторой абзац.", File: "1.txt"}},
		},
		{
			name:    "first line becomes the title and leaves the text",
			entries: [][2]string{{"ch1.txt", "Глава 1. Начало\n\nТекст главы.\n"}},
			opts:    Options{FirstLineIsTitle: true},
			want:    []Chapter{{Number: 1, Title: "Глава 1. Начало", Text: "Текст главы.", File: "ch1.txt"}},
		},
		{
			name:    "without the option the first line stays in the text",
			entries: [][2]string{{"ch1.txt", "Глава 1. Начало\n\nТекст главы.\n"}},
			want:    []Chapter{{Number: 1, Text: "Глава 1. Начало\n\nТекст главы.", File: "ch1.txt"}},
		},
		{
			name:    "number comes from the base name, first integer wins",
			entries: [][2]string{{"vol2/глава-007-часть-3.txt", "Текст."}},
			want:    []Chapter{{Number: 7, Text: "Текст.", File: "vol2/глава-007-часть-3.txt"}},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseZipBytes(t, c.entries, c.opts)
			if err != nil {
				t.Fatalf("ParseZip: %v", err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d chapters (%+v), want %d", len(got), got, len(c.want))
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("chapter %d = %+v, want %+v", i, got[i], c.want[i])
				}
			}
		})
	}
}

func TestParseZipErrors(t *testing.T) {
	cases := []struct {
		name     string
		entries  [][2]string
		opts     Options
		wantSubs []string
	}{
		{
			name:     "file without a number",
			entries:  [][2]string{{"ch1.txt", "Первая."}, {"prologue.txt", "Пролог."}, {"epilogue.txt", "Эпилог."}},
			wantSubs: []string{"prologue.txt", "epilogue.txt", "number"},
		},
		{
			name:     "duplicate chapter numbers",
			entries:  [][2]string{{"ch1.txt", "a"}, {"chapter-1.txt", "b"}},
			wantSubs: []string{"1", "duplicate"},
		},
		{
			name:     "empty chapter",
			entries:  [][2]string{{"ch1.txt", "Первая."}, {"ch2.txt", "   \n\n"}},
			wantSubs: []string{"ch2.txt", "empty"},
		},
		{
			name:     "title-only chapter is empty",
			entries:  [][2]string{{"ch1.txt", "Глава 1\n"}},
			opts:     Options{FirstLineIsTitle: true},
			wantSubs: []string{"ch1.txt", "empty"},
		},
		{
			name:     "no txt files at all",
			entries:  [][2]string{{"readme.md", "nope"}},
			wantSubs: []string{"no .txt"},
		},
		{
			name:     "invalid utf-8",
			entries:  [][2]string{{"ch1.txt", "\xff\xfe\x00text"}},
			wantSubs: []string{"ch1.txt", "UTF-8"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseZipBytes(t, c.entries, c.opts)
			if err == nil {
				t.Fatalf("ParseZip accepted %s", c.name)
			}
			for _, sub := range c.wantSubs {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q does not mention %q", err, sub)
				}
			}
		})
	}
}

func TestParseZipNotAZip(t *testing.T) {
	body := []byte("this is not a zip archive")
	if _, err := ParseZip(bytes.NewReader(body), int64(len(body)), Options{}); err == nil {
		t.Fatal("ParseZip accepted a non-zip body")
	}
}

func TestParseSingleText(t *testing.T) {
	re := regexp.MustCompile(`^Глава\s+\d+`)
	in := "Предисловие переводчика.\r\n\r\nГлава 1. Начало\r\nПервый текст.   \r\n\r\n\r\n\r\nЕщё абзац.\r\nГлава 2. Продолжение\r\nВторой текст.\r\n"

	got, err := ParseSingleText(strings.NewReader(in), re, Options{})
	if err != nil {
		t.Fatalf("ParseSingleText: %v", err)
	}
	want := []Chapter{
		{Number: 1, Title: "Глава 1. Начало", Text: "Первый текст.\n\nЕщё абзац."},
		{Number: 2, Title: "Глава 2. Продолжение", Text: "Второй текст."},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d chapters (%+v), want %d", len(got), got, len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("chapter %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseSingleTextErrors(t *testing.T) {
	re := regexp.MustCompile(`^Глава\s+\d+`)

	if _, err := ParseSingleText(strings.NewReader("Просто текст без заголовков.\n"), re, Options{}); err == nil {
		t.Fatal("ParseSingleText accepted a text the regex never matches")
	} else if !strings.Contains(err.Error(), "matched no") {
		t.Errorf("error %q should explain that the regex matched nothing", err)
	}

	_, err := ParseSingleText(strings.NewReader("Глава 1. Начало\nТекст.\nГлава 2. Пустая\n\nГлава 3. Третья\nТекст.\n"), re, Options{})
	if err == nil {
		t.Fatal("ParseSingleText accepted an empty chapter")
	}
	for _, sub := range []string{"empty", "Глава 2. Пустая"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("error %q does not mention %q", err, sub)
		}
	}

	if _, err := ParseSingleText(strings.NewReader("Глава 1\nТекст.\n"), nil, Options{}); err == nil {
		t.Fatal("ParseSingleText accepted a nil regex")
	}
}
