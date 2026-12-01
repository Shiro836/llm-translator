// e2efixture builds the real-data e2e fixture (PLANS §3.8) from a registered
// source site:
//
//	e2efixture -site shuhaige search <query>             — search the site
//	e2efixture -site shuhaige list <bookID> [n]          — list the first n chapters
//	e2efixture -site shuhaige dump <bookID> <n> <outdir> — fetch the first n chapters
//	                                                       into outdir/NNN.txt + book.json
//
// Chapters are written as "<title>\n\n<text>" and numbered by the ordinal the
// site's chapter list gives them. Requests are spaced out (>=700ms) on top of
// the fetchers' own rate limiting.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/forsen/llm_translator/internal/fetcher"
)

const requestGap = 700 * time.Millisecond

func main() {
	siteID := flag.String("site", "shuhaige", "source site: shuhaige | quanben")
	lang := flag.String("lang", "zh", "source language recorded in book.json")
	flag.Usage = usage
	flag.Parse()

	args := flag.Args()
	if len(args) < 2 {
		usage()
		os.Exit(2)
	}

	site, err := siteByID(*siteID)
	must(err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	switch args[0] {
	case "search":
		books, err := site.SearchBooks(ctx, args[1])
		must(err)
		for _, b := range books {
			fmt.Printf("%s\t%s\t%s\tchapters=%d\n", b.BookID, b.Title, b.Author, b.TotalChapters)
		}
	case "list":
		n := 30
		if len(args) > 2 {
			n, err = strconv.Atoi(args[2])
			must(err)
		}
		chapters, err := site.FetchChapterList(ctx, args[1])
		must(err)
		fmt.Printf("total=%d\n", len(chapters))
		for i, c := range chapters {
			if i >= n {
				break
			}
			fmt.Printf("%d\t%s\t%s\n", c.Ordinal, c.Title, c.URL)
		}
	case "dump":
		if len(args) < 4 {
			usage()
			os.Exit(2)
		}
		n, err := strconv.Atoi(args[2])
		must(err)
		must(dump(ctx, site, args[1], n, args[3], *lang))
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: e2efixture [-site shuhaige] [-lang zh] search <query> | list <bookID> [n] | dump <bookID> <n> <outdir>")
	flag.PrintDefaults()
}

func siteByID(id string) (fetcher.Site, error) {
	switch id {
	case "shuhaige":
		return fetcher.NewShuhaige(), nil
	case "quanben":
		return fetcher.NewQuanben(), nil
	default:
		return nil, fmt.Errorf("unknown site %q", id)
	}
}

type dumpedChapter struct {
	Ordinal int    `json:"ordinal"`
	Title   string `json:"title"`
	File    string `json:"file"`
	URL     string `json:"url"`
	Chars   int    `json:"chars"`
}

func dump(ctx context.Context, site fetcher.Site, bookID string, n int, outDir, lang string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	meta, err := site.FetchBookMeta(ctx, bookID)
	if err != nil {
		return fmt.Errorf("book meta: %w", err)
	}
	chapters, err := site.FetchChapterList(ctx, bookID)
	if err != nil {
		return fmt.Errorf("chapter list: %w", err)
	}
	if len(chapters) < n {
		return fmt.Errorf("book has %d chapters, asked for %d", len(chapters), n)
	}

	var dumped []dumpedChapter
	for _, c := range chapters[:n] {
		raw, err := site.FetchChapter(ctx, c.URL)
		if err != nil {
			return fmt.Errorf("chapter %d (%s): %w", c.Ordinal, c.URL, err)
		}
		title := raw.Title
		if title == "" {
			title = c.Title
		}
		name := fmt.Sprintf("%03d.txt", c.Ordinal)
		body := title + "\n\n" + raw.Content
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(body), 0o644); err != nil {
			return err
		}
		dumped = append(dumped, dumpedChapter{Ordinal: c.Ordinal, Title: title, File: name, URL: c.URL, Chars: len([]rune(raw.Content))})
		fmt.Printf("ch %d %s (%d chars)\n", c.Ordinal, title, len([]rune(raw.Content)))
		time.Sleep(requestGap)
	}

	book := map[string]any{
		"site":           site.ID(),
		"book_id":        bookID,
		"title":          meta.Title,
		"author":         meta.Author,
		"description":    meta.Description,
		"cover_url":      meta.CoverURL,
		"source_lang":    lang,
		"total_chapters": meta.TotalChapters,
		"fetched_at":     time.Now().UTC().Format(time.RFC3339),
		"chapters":       dumped,
	}
	b, err := json.MarshalIndent(book, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "book.json"), append(b, '\n'), 0o644)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}
