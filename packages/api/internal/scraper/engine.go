package scraper

import (
	"context"
	"errors"
	"fmt"

	"github.com/Michael-Obele/tomoshibi/internal/domain"
)

type fallbackScraper struct {
	primary  domain.Scraper
	fallback domain.Scraper
}

var (
	_ domain.Scraper = (*fallbackScraper)(nil)
	_ browserFetcher = (*fallbackScraper)(nil)
)

// NewFallbackScraper wraps primary with a single fallback for transport failures.
func NewFallbackScraper(primary, fallback domain.Scraper) domain.Scraper {
	return &fallbackScraper{primary: primary, fallback: fallback}
}

func (s *fallbackScraper) Scrape(ctx context.Context, url string, opts domain.ScrapeOptions) (*domain.ScrapeResult, error) {
	res, err := s.primary.Scrape(ctx, url, opts)
	if err == nil {
		return res, nil
	}

	// Blocks and HTTP status errors are definitive; a second scraper cannot fix them.
	var blocked *BlockedError
	var status *StatusError
	if errors.As(err, &blocked) || errors.As(err, &status) {
		return nil, err
	}
	if s.fallback == nil {
		return nil, err // no fallback configured; keep the original failure
	}

	return s.fallback.Scrape(ctx, url, opts)
}

func (s *fallbackScraper) FetchHTML(ctx context.Context, url string) (string, error) {
	if f, ok := s.primary.(browserFetcher); ok {
		return f.FetchHTML(ctx, url)
	}
	if f, ok := s.fallback.(browserFetcher); ok {
		return f.FetchHTML(ctx, url)
	}
	return "", fmt.Errorf("fallbackScraper: neither primary nor fallback implements FetchHTML")
}
