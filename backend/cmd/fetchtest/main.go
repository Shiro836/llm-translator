package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/forsen/llm_translator/internal/fetcher"
	"github.com/forsen/llm_translator/pkg/browser"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: fetchtest <test>")
		fmt.Println("  quanben:  qsearch, qmeta, qchapter, qlist")
		fmt.Println("  69shu:    69search, 69meta, 69list, 69chapter")
		fmt.Println("  ixdzs8:   ixsearch, ixmeta, ixlist")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	br := browser.New()
	defer br.Close()

	q := fetcher.NewQuanben()
	s69 := fetcher.NewShu69(br)
	ix := fetcher.NewIxdzs8(br)

	switch os.Args[1] {
	// === Quanben ===
	case "qsearch":
		books, err := q.SearchBooks(ctx, "武极天下")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printBooks(books)

	case "qmeta":
		meta, err := q.FetchBookMeta(ctx, "wujitianxia")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printMeta(meta)

	case "qlist":
		chapters, err := q.FetchChapterList(ctx, "wujitianxia")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printChapters(chapters)

	case "qchapter":
		ch, err := q.FetchChapter(ctx, "https://www.quanben.io/n/wujitianxia/1.html")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printChapter(ch)

	// === 69shu ===
	case "69search":
		books, err := s69.SearchBooks(ctx, "武极天下")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printBooks(books)

	case "69meta":
		id := "38648"
		if len(os.Args) > 2 {
			id = os.Args[2]
		}
		meta, err := s69.FetchBookMeta(ctx, id)
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printMeta(meta)

	case "69list":
		id := "38648"
		if len(os.Args) > 2 {
			id = os.Args[2]
		}
		chapters, err := s69.FetchChapterList(ctx, id)
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printChapters(chapters)

	case "69chapter":
		url := "https://www.69shu.xyz/txt/38648/24578498"
		if len(os.Args) > 2 {
			url = os.Args[2]
		}
		ch, err := s69.FetchChapter(ctx, url)
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printChapter(ch)

	// === ixdzs8 ===
	case "ixsearch":
		books, err := ix.SearchBooks(ctx, "武极天下")
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printBooks(books)

	case "ixmeta":
		id := "17542"
		if len(os.Args) > 2 {
			id = os.Args[2]
		}
		meta, err := ix.FetchBookMeta(ctx, id)
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printMeta(meta)

	case "ixlist":
		id := "17542"
		if len(os.Args) > 2 {
			id = os.Args[2]
		}
		chapters, err := ix.FetchChapterList(ctx, id)
		if err != nil {
			fmt.Println("ERROR:", err)
			return
		}
		printChapters(chapters)

	default:
		fmt.Println("unknown test:", os.Args[1])
	}
}

func printBooks(books []fetcher.BookMeta) {
	fmt.Printf("Found %d books\n", len(books))
	for i, b := range books {
		fmt.Printf("  [%d] ID=%s Title=%s Author=%s\n", i, b.BookID, b.Title, b.Author)
		if i >= 9 {
			fmt.Println("  ...")
			break
		}
	}
}

func printMeta(meta *fetcher.BookMeta) {
	fmt.Printf("Title=%s Author=%s Chapters=%d\n", meta.Title, meta.Author, meta.TotalChapters)
	desc := meta.Description
	if len(desc) > 200 {
		desc = desc[:200]
	}
	fmt.Printf("Description=%s\n", desc)
	fmt.Printf("Cover=%s\n", meta.CoverURL)
}

func printChapters(chapters []fetcher.ChapterMeta) {
	fmt.Printf("Found %d chapters\n", len(chapters))
	for i, c := range chapters {
		fmt.Printf("  [%d] ord=%d title=%s\n", i, c.Ordinal, c.Title)
		if i >= 4 {
			fmt.Println("  ...")
			break
		}
	}
}

func printChapter(ch *fetcher.RawChapter) {
	fmt.Printf("Title=%s\n", ch.Title)
	content := ch.Content
	if len(content) > 300 {
		content = content[:300]
	}
	fmt.Printf("Content=%s\n", content)
}
