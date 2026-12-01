// Package e2e holds the real-data end-to-end test (PLANS §3.8) and the loader
// for its fixture in backend/testdata/e2e.
//
// The fixture is one real book — 修罗武神 / «Воинственный Бог Асура»
// (shuhaige book 58049):
//
//	cn/  NNN.txt (first line title, blank line, text) + book.json — the first
//	     20 source chapters, dumped with cmd/e2efixture.
//	ru/  NNN.txt (first line title) + chapters.json — a human Russian
//	     translation of chapters 1–10, used to exercise the import path.
//
// RU chapter N corresponds to CN chapter N. Only the loader lives here without
// a build tag (it is covered by a cheap unit test); the test that spends money
// on real LLM calls is behind `-tags e2e`.
package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Chapter is one chapter of the fixture.
type Chapter struct {
	Ordinal int
	Title   string
	Text    string
}

// Book is the source-language side of the fixture (cn/book.json + cn/NNN.txt).
type Book struct {
	Site          string    `json:"site"`
	BookID        string    `json:"book_id"`
	Title         string    `json:"title"`
	Author        string    `json:"author"`
	Description   string    `json:"description"`
	CoverURL      string    `json:"cover_url"`
	SourceLang    string    `json:"source_lang"`
	TotalChapters int       `json:"total_chapters"`
	Chapters      []Chapter `json:"-"`

	Entries []struct {
		Ordinal int    `json:"ordinal"`
		Title   string `json:"title"`
		File    string `json:"file"`
		URL     string `json:"url"`
	} `json:"chapters"`
}

// Dir resolves backend/testdata/e2e/<name> relative to this file, so tests can
// run from any working directory.
func Dir(name string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata", "e2e", name)
}

// FixtureName selects the fixture under testdata/e2e: E2E_FIXTURE, or "mga"
// (修罗武神, the original fixture) when unset. Known: "mga", "fcia"
// (家族修仙：我以子嗣登仙 — 20 CN + 20 human RU chapters, name-heavy).
func FixtureName() string {
	if n := os.Getenv("E2E_FIXTURE"); n != "" {
		return n
	}
	return "mga"
}

// LoadCN reads the source-language fixture (20 chapters).
func LoadCN() (*Book, error) {
	dir := filepath.Join(Dir(FixtureName()), "cn")
	raw, err := os.ReadFile(filepath.Join(dir, "book.json"))
	if err != nil {
		return nil, fmt.Errorf("read book.json: %w", err)
	}
	var b Book
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("parse book.json: %w", err)
	}
	if len(b.Entries) == 0 {
		return nil, fmt.Errorf("book.json lists no chapters")
	}
	for i, e := range b.Entries {
		if e.Ordinal != i+1 {
			return nil, fmt.Errorf("chapter %d has ordinal %d: the fixture must be chapters 1..n without gaps", i+1, e.Ordinal)
		}
		title, text, err := readChapterFile(filepath.Join(dir, e.File))
		if err != nil {
			return nil, err
		}
		if title != e.Title {
			return nil, fmt.Errorf("%s: title %q does not match book.json (%q)", e.File, title, e.Title)
		}
		b.Chapters = append(b.Chapters, Chapter{Ordinal: e.Ordinal, Title: title, Text: text})
	}
	return &b, nil
}

// LoadRU reads the human Russian translation (chapters 1–10).
func LoadRU() ([]Chapter, error) {
	dir := filepath.Join(Dir(FixtureName()), "ru")
	raw, err := os.ReadFile(filepath.Join(dir, "chapters.json"))
	if err != nil {
		return nil, fmt.Errorf("read chapters.json: %w", err)
	}
	var meta []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("parse chapters.json: %w", err)
	}
	var chapters []Chapter
	for i, m := range meta {
		if m.Number != i+1 {
			return nil, fmt.Errorf("ru chapter %d has number %d: the fixture must be chapters 1..n without gaps", i+1, m.Number)
		}
		name := fmt.Sprintf("%03d.txt", m.Number)
		title, text, err := readChapterFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if title != m.Title {
			return nil, fmt.Errorf("%s: title %q does not match chapters.json (%q)", name, title, m.Title)
		}
		chapters = append(chapters, Chapter{Ordinal: m.Number, Title: title, Text: text})
	}
	return chapters, nil
}

// readChapterFile splits a fixture file into its first-line title and the rest.
func readChapterFile(path string) (title, text string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	body := strings.ReplaceAll(string(raw), "\r\n", "\n")
	title, rest, found := strings.Cut(body, "\n")
	if !found {
		return "", "", fmt.Errorf("%s: expected a title line followed by the text", filepath.Base(path))
	}
	title = strings.TrimSpace(title)
	text = strings.TrimSpace(rest)
	if title == "" || text == "" {
		return "", "", fmt.Errorf("%s: empty title or text", filepath.Base(path))
	}
	return title, text, nil
}

// ZipRU builds the upload the import path expects (one UTF-8 .txt per chapter,
// chapter number in the file name, first line = title) in memory, so no binary
// blob has to live in the repo.
func ZipRU(chapters []Chapter) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, c := range chapters {
		w, err := zw.Create(fmt.Sprintf("%03d.txt", c.Ordinal))
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, c.Title+"\n\n"+c.Text+"\n"); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// CheckAlignment verifies that RU chapter N really is the translation of CN
// chapter N — a broken fixture must fail fast, before any money is spent on
// LLM calls. The check is by hand-verified title keywords of the first three
// chapters plus the chapter count.
func CheckAlignment(cn *Book, ru []Chapter) error {
	if len(cn.Chapters) < len(ru) {
		return fmt.Errorf("cn fixture has %d chapters, ru has %d", len(cn.Chapters), len(ru))
	}
	type pair struct {
		ordinal int
		cnPart  string
		ruPart  string
	}
	known := map[string][]pair{
		"mga": {
			{1, "外门弟子", "Ученики перед входом"},
			{2, "美女长老", "Красотка"},
			{3, "考核开始", "Начало экзамена"},
		},
		"fcia": {
			{1, "灵根提升", "улучшение духовного корня"},
			{2, "有子青旺", "Сын Цинван"},
			{3, "修枝松土", "обрезка веток"},
		},
	}
	pairs, ok := known[FixtureName()]
	if !ok {
		return fmt.Errorf("no alignment pairs known for fixture %q", FixtureName())
	}
	for _, p := range pairs {
		cnTitle := cn.Chapters[p.ordinal-1].Title
		ruTitle := ru[p.ordinal-1].Title
		if !strings.Contains(cnTitle, p.cnPart) {
			return fmt.Errorf("cn chapter %d is %q, expected it to contain %q", p.ordinal, cnTitle, p.cnPart)
		}
		if !strings.Contains(ruTitle, p.ruPart) {
			return fmt.Errorf("ru chapter %d is %q, expected it to contain %q", p.ordinal, ruTitle, p.ruPart)
		}
	}
	return nil
}
