// Package music turns links from streaming services into playable tracks.
//
// Each service is a Provider. Adding a new service means implementing the
// Provider interface, registering it in NewRegistry, and (optionally) adding a
// player adapter in web/static/js/player.js; services without an adapter fall
// back to a plain iframe of Track.EmbedURL with manual "next".
package music

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/FizzyGalacticus/bside/internal/apperr"
)

// Track is a resolved, embeddable song.
type Track struct {
	Provider   string `json:"provider"`
	ProviderID string `json:"providerId"`
	URL        string `json:"url"`
	EmbedURL   string `json:"embedUrl"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	ArtworkURL string `json:"artworkUrl"`
	DurationMS int64  `json:"durationMs"`
}

// Provider recognizes and describes links for one streaming service.
type Provider interface {
	// Name is the stable identifier stored with submissions.
	Name() string
	// Parse extracts a track reference from a URL without network access.
	// ok is false when the URL doesn't belong to this provider.
	Parse(u *url.URL) (t *Track, ok bool, err error)
	// Enrich fills in metadata (title, artist, artwork, ...) best-effort.
	Enrich(ctx context.Context, f *Fetcher, t *Track) error
}

// Registry resolves links against all known providers.
type Registry struct {
	providers []Provider
	fetcher   *Fetcher
}

// NewRegistry returns a registry with every built-in provider.
func NewRegistry() *Registry {
	return &Registry{
		providers: []Provider{&Spotify{}, &YouTube{}, &AppleMusic{}},
		fetcher:   &Fetcher{Client: &http.Client{Timeout: 10 * time.Second}},
	}
}

// Names lists the registered providers.
func (r *Registry) Names() []string {
	out := make([]string, len(r.providers))
	for i, p := range r.providers {
		out[i] = p.Name()
	}
	return out
}

// shortLinkHosts redirect to a canonical URL that we can parse.
var shortLinkHosts = map[string]bool{"spotify.link": true, "spoti.fi": true}

// Resolve turns a pasted link into a Track, fetching metadata when possible.
func (r *Registry) Resolve(ctx context.Context, raw string) (*Track, error) {
	u, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	if shortLinkHosts[u.Host] {
		if u, err = r.fetcher.FinalURL(ctx, u.String()); err != nil {
			return nil, apperr.BadRequest("couldn't follow that short link")
		}
	}
	for _, p := range r.providers {
		t, ok, err := p.Parse(u)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		// Metadata is nice-to-have; a failure here shouldn't block a submission.
		_ = p.Enrich(ctx, r.fetcher, t)
		if t.Title == "" {
			t.Title = "Untitled track"
		}
		return t, nil
	}
	return nil, apperr.BadRequest("unsupported link: paste a Spotify, Apple Music or YouTube song link")
}

func parseURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "spotify:") {
		// spotify:track:ID URIs
		parts := strings.Split(raw, ":")
		if len(parts) == 3 {
			raw = "https://open.spotify.com/" + parts[1] + "/" + parts[2]
		}
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, apperr.BadRequest("that doesn't look like a link")
	}
	u.Host = strings.ToLower(u.Host)
	return u, nil
}

// Fetcher performs outbound HTTP requests for metadata.
type Fetcher struct {
	Client *http.Client
}

const userAgent = "Mozilla/5.0 (compatible; BSide/1.0)"

func (f *Fetcher) get(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "en")
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	return resp, nil
}

// JSON fetches and decodes a JSON document.
func (f *Fetcher) JSON(ctx context.Context, rawURL string, dst any) error {
	resp, err := f.get(ctx, rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
}

// HTMLMeta fetches a page and returns its <meta property|name=... content=...> tags.
func (f *Fetcher) HTMLMeta(ctx context.Context, rawURL string) (map[string]string, error) {
	resp, err := f.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	return parseMeta(string(body)), nil
}

// FinalURL follows redirects and returns where they end up.
func (f *Fetcher) FinalURL(ctx context.Context, rawURL string) (*url.URL, error) {
	resp, err := f.get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	u := resp.Request.URL
	u.Host = strings.ToLower(u.Host)
	return u, nil
}

var (
	metaTagRE  = regexp.MustCompile(`(?is)<meta\s+[^>]*>`)
	metaAttrRE = regexp.MustCompile(`(?is)(property|name|content)\s*=\s*("([^"]*)"|'([^']*)')`)
)

func parseMeta(doc string) map[string]string {
	out := map[string]string{}
	for _, tag := range metaTagRE.FindAllString(doc, -1) {
		var key, content string
		for _, m := range metaAttrRE.FindAllStringSubmatch(tag, -1) {
			val := m[3] + m[4]
			switch strings.ToLower(m[1]) {
			case "content":
				content = val
			default:
				key = strings.ToLower(val)
			}
		}
		if key != "" {
			if _, seen := out[key]; !seen {
				out[key] = html.UnescapeString(content)
			}
		}
	}
	return out
}
