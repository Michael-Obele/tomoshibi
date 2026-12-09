package app

import (
	"context"
	"fmt"

	"github.com/Michael-Obele/tomoshibi/internal/domain"
	"github.com/Michael-Obele/tomoshibi/internal/scraper"
	"github.com/Michael-Obele/tomoshibi/internal/search"
)

// browserSearchRung builds the browser-backed search engine (D32): free
// browser access first, paid APIs last in the hybrid chain.
func browserSearchRung(tr *scraper.BridgeTransport) search.Service {
	if tr == nil {
		return nil
	}
	return search.NewBrowserService(bridgeFetcher{tr: tr}, search.BrowserDDG)
}

// bridgeFetcher reads a URL through the user's signed-in browser, so it
// lives at the composition root: internal/search defines only the seam.
type bridgeFetcher struct{ tr *scraper.BridgeTransport }

func (f bridgeFetcher) FetchHTML(ctx context.Context, rawURL string) (string, error) {
	return f.fetch(ctx, rawURL, nil)
}

// FetchHTMLWithActions drives the page first; only the consent-wall retry
// needs it, because a wall can be answered but not read past.
func (f bridgeFetcher) FetchHTMLWithActions(ctx context.Context, rawURL string, actions []search.FetchAction) (string, error) {
	converted := make([]domain.Action, 0, len(actions))
	for _, a := range actions {
		converted = append(converted, domain.Action{
			Type: a.Type, Selector: a.Selector, Script: a.Script, Ms: a.Ms,
		})
	}
	return f.fetch(ctx, rawURL, converted)
}

// fetch uses FetchRaw, not a full scrape: the SERP parser decides what a
// challenge is, which is more precise than the generic content detector.
func (f bridgeFetcher) fetch(ctx context.Context, rawURL string, actions []domain.Action) (string, error) {
	html, err := f.tr.FetchRaw(ctx, rawURL, domain.ScrapeOptions{Actions: actions})
	if err != nil {
		return "", err
	}
	if html == "" {
		return "", fmt.Errorf("browser returned no HTML for %s", rawURL)
	}
	return html, nil
}
