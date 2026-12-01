package service

import (
	"context"

	"github.com/forsen/llm_translator/internal/fetcher"
)

type SiteService struct {
	registry *fetcher.Registry
}

func NewSiteService(registry *fetcher.Registry) *SiteService {
	return &SiteService{registry: registry}
}

func (s *SiteService) List() []fetcher.SiteInfo {
	sites := s.registry.List()
	out := make([]fetcher.SiteInfo, len(sites))
	for i, site := range sites {
		out[i] = fetcher.SiteInfo{
			ID:   site.ID(),
			Name: site.Name(),
		}
	}
	return out
}

func (s *SiteService) SearchBooks(ctx context.Context, siteID, query string) ([]fetcher.BookMeta, error) {
	site, err := s.registry.Get(siteID)
	if err != nil {
		return nil, err
	}
	return site.SearchBooks(ctx, query)
}

func (s *SiteService) FetchBookMeta(ctx context.Context, siteID, bookID string) (*fetcher.BookMeta, error) {
	site, err := s.registry.Get(siteID)
	if err != nil {
		return nil, err
	}
	return site.FetchBookMeta(ctx, bookID)
}

func (s *SiteService) FetchChapterList(ctx context.Context, siteID, bookID string) ([]fetcher.ChapterMeta, error) {
	site, err := s.registry.Get(siteID)
	if err != nil {
		return nil, err
	}
	return site.FetchChapterList(ctx, bookID)
}
