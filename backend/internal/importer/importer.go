// Package importer parses uploads of already-translated books (§3.6) into
// chapters. It is pure: no DB, no HTTP, no alignment against the originals —
// that is the caller's job (server.planImport).
//
// Two input shapes are supported:
//   - a ZIP of UTF-8 .txt files, one file per chapter, the chapter number taken
//     from the file name;
//   - one big UTF-8 .txt split by a user-supplied chapter-heading regex.
//
// Anything ambiguous is an error listing the offending files — an import that
// silently drops or renumbers chapters is worse than no import at all.
package importer

import (
	"archive/zip"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Chapter is one parsed chapter of the upload.
type Chapter struct {
	// Number is the chapter number as the upload states it (file name in zip
	// mode, position in text mode). It is NOT the target ordinal — the import
	// plan adds the user's offset.
	Number int
	Title  string
	Text   string
	// File is the archive entry the chapter came from (empty in text mode).
	File string
}

// Options control parsing of both input shapes.
type Options struct {
	// FirstLineIsTitle moves the first non-empty line of a zip entry into
	// Title. Ignored in text mode, where the matched heading line is the title.
	FirstLineIsTitle bool
}

var firstIntRe = regexp.MustCompile(`[0-9]+`)

// ParseZip reads a ZIP of UTF-8 .txt files, one per chapter.
func ParseZip(r io.ReaderAt, size int64, opts Options) ([]Chapter, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("read zip: %w", err)
	}

	var chapters []Chapter
	var noNumber []string
	byNumber := map[int]string{}
	var duplicates []string
	var empty []string
	var notUTF8 []string

	for _, f := range zr.File {
		if !isChapterEntry(f.Name) {
			continue
		}

		num, ok := chapterNumber(f.Name)
		if !ok {
			noNumber = append(noNumber, f.Name)
			continue
		}
		if prev, seen := byNumber[num]; seen {
			duplicates = append(duplicates, fmt.Sprintf("%d (%s, %s)", num, prev, f.Name))
			continue
		}
		byNumber[num] = f.Name

		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", f.Name, err)
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f.Name, err)
		}
		if !utf8.Valid(raw) {
			notUTF8 = append(notUTF8, f.Name)
			continue
		}

		ch := Chapter{Number: num, File: f.Name}
		text := Normalize(string(raw))
		if opts.FirstLineIsTitle {
			ch.Title, text = splitTitle(text)
		}
		ch.Text = text
		if ch.Text == "" {
			empty = append(empty, f.Name)
			continue
		}
		chapters = append(chapters, ch)
	}

	if len(noNumber) > 0 {
		return nil, fmt.Errorf("no chapter number in the file name of: %s", strings.Join(noNumber, ", "))
	}
	if len(duplicates) > 0 {
		return nil, fmt.Errorf("duplicate chapter numbers: %s", strings.Join(duplicates, "; "))
	}
	if len(notUTF8) > 0 {
		return nil, fmt.Errorf("not valid UTF-8: %s", strings.Join(notUTF8, ", "))
	}
	if len(empty) > 0 {
		return nil, fmt.Errorf("empty chapters: %s", strings.Join(empty, ", "))
	}
	if len(chapters) == 0 {
		return nil, fmt.Errorf("archive contains no .txt chapter files")
	}

	sort.Slice(chapters, func(i, j int) bool { return chapters[i].Number < chapters[j].Number })
	return chapters, nil
}

// ParseSingleText splits one big .txt into chapters: every line matching
// splitRe starts a new chapter and is its title; chapters are numbered 1..n in
// document order. Text before the first heading (translator's foreword, table
// of contents) is dropped.
func ParseSingleText(r io.Reader, splitRe *regexp.Regexp, opts Options) ([]Chapter, error) {
	if splitRe == nil {
		return nil, fmt.Errorf("a chapter-heading regex is required in text mode")
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("upload is not valid UTF-8")
	}

	lines := strings.Split(Normalize(string(raw)), "\n")

	var chapters []Chapter
	var bodies [][]string
	for _, line := range lines {
		if splitRe.MatchString(line) {
			chapters = append(chapters, Chapter{Number: len(chapters) + 1, Title: strings.TrimSpace(line)})
			bodies = append(bodies, nil)
			continue
		}
		if len(chapters) == 0 {
			continue // preamble before the first heading
		}
		bodies[len(bodies)-1] = append(bodies[len(bodies)-1], line)
	}

	if len(chapters) == 0 {
		return nil, fmt.Errorf("the chapter-heading regex matched no line of the upload")
	}

	var empty []string
	for i := range chapters {
		chapters[i].Text = strings.TrimSpace(strings.Join(bodies[i], "\n"))
		if chapters[i].Text == "" {
			empty = append(empty, fmt.Sprintf("%d (%s)", chapters[i].Number, chapters[i].Title))
		}
	}
	if len(empty) > 0 {
		return nil, fmt.Errorf("empty chapters: %s", strings.Join(empty, "; "))
	}
	return chapters, nil
}

// isChapterEntry reports whether a zip entry is a candidate chapter file:
// a .txt file that is not a directory, not inside the macOS resource-fork
// directory and not an AppleDouble sidecar (`._name.txt`, a byte-for-byte
// number duplicate of the real file).
func isChapterEntry(name string) bool {
	if strings.HasSuffix(name, "/") {
		return false
	}
	if !strings.EqualFold(path.Ext(name), ".txt") {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "__MACOSX" {
			return false
		}
	}
	return !strings.HasPrefix(path.Base(name), "._")
}

// chapterNumber extracts the first integer of the entry's base name.
func chapterNumber(name string) (int, bool) {
	base := path.Base(name)
	base = strings.TrimSuffix(base, path.Ext(base))
	m := firstIntRe.FindString(base)
	if m == "" {
		return 0, false
	}
	n, err := strconv.Atoi(m)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Normalize turns an uploaded chapter body into the text we store: LF line
// endings, no trailing whitespace on a line, runs of three or more blank lines
// collapsed to a single blank line, no leading/trailing blank lines.
func Normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blanks := 0
	flush := func() {
		if blanks >= 3 {
			blanks = 1
		}
		for ; blanks > 0; blanks-- {
			out = append(out, "")
		}
	}
	for _, line := range lines {
		line = strings.TrimRight(line, " \t\v\f\u00a0")
		if line == "" {
			blanks++
			continue
		}
		flush()
		out = append(out, line)
	}
	flush()

	return strings.TrimSpace(strings.Join(out, "\n"))
}

// splitTitle removes the first non-empty line from text and returns it as the
// title.
func splitTitle(text string) (title, rest string) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		return strings.TrimSpace(line), strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
	}
	return "", text
}
