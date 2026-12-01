package fetcher

import "context"

type BookMeta struct {
	BookID      string
	Title       string
	Author      string
	Description string
	CoverURL    string
	TotalChapters int
}

type ChapterMeta struct {
	Ordinal int
	Title   string
	URL     string
}

type RawChapter struct {
	Title   string
	Content string
}

type SiteInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Site interface {
	ID() string
	Name() string

	SearchBooks(ctx context.Context, query string) ([]BookMeta, error)
	FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error)
	FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error)
	FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error)
}
