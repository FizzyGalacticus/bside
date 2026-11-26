package music

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/FizzyGalacticus/bside/internal/apperr"
)

// Spotify handles open.spotify.com track links.
type Spotify struct{}

var _ Provider = (*Spotify)(nil)

var spotifyIDRE = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)

func (*Spotify) Name() string { return "spotify" }

func (*Spotify) Parse(u *url.URL) (*Track, bool, error) {
	if u.Host != "open.spotify.com" && u.Host != "play.spotify.com" {
		return nil, false, nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
		parts = parts[1:]
	}
	if len(parts) > 0 && parts[0] == "embed" {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[0] != "track" {
		return nil, true, apperr.BadRequest("only Spotify song (track) links are supported, not albums or playlists")
	}
	id := parts[1]
	if !spotifyIDRE.MatchString(id) {
		return nil, true, apperr.BadRequest("that Spotify link is missing a valid track id")
	}
	return &Track{
		Provider:   "spotify",
		ProviderID: id,
		URL:        "https://open.spotify.com/track/" + id,
		EmbedURL:   "https://open.spotify.com/embed/track/" + id,
	}, true, nil
}

func (*Spotify) Enrich(ctx context.Context, f *Fetcher, t *Track) error {
	// The public track page carries Open Graph tags including the artist and
	// duration, which the oEmbed endpoint lacks.
	meta, err := f.HTMLMeta(ctx, t.URL)
	if err == nil {
		t.Title = strings.TrimSpace(meta["og:title"])
		t.ArtworkURL = meta["og:image"]
		// og:description looks like "Artist · Album · Song · 2021"
		if desc := meta["og:description"]; desc != "" {
			t.Artist = strings.TrimSpace(strings.Split(desc, "·")[0])
		}
		if secs, err := strconv.ParseInt(meta["music:duration"], 10, 64); err == nil {
			t.DurationMS = secs * 1000
		}
	}
	if t.Title != "" {
		return nil
	}
	var oe struct {
		Title        string `json:"title"`
		ThumbnailURL string `json:"thumbnail_url"`
	}
	if err := f.JSON(ctx, "https://open.spotify.com/oembed?url="+url.QueryEscape(t.URL), &oe); err != nil {
		return err
	}
	t.Title, t.ArtworkURL = oe.Title, oe.ThumbnailURL
	return nil
}

// YouTube handles youtube.com, music.youtube.com and youtu.be links.
type YouTube struct{}

var _ Provider = (*YouTube)(nil)

var youtubeIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

func (*YouTube) Name() string { return "youtube" }

func (*YouTube) Parse(u *url.URL) (*Track, bool, error) {
	host := strings.TrimPrefix(strings.TrimPrefix(u.Host, "www."), "m.")
	var id string
	switch host {
	case "youtu.be":
		id = strings.Trim(u.Path, "/")
	case "youtube.com", "music.youtube.com", "youtube-nocookie.com":
		id = u.Query().Get("v")
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if id == "" && len(parts) == 2 {
			switch parts[0] {
			case "shorts", "embed", "live", "v":
				id = parts[1]
			}
		}
	default:
		return nil, false, nil
	}
	if !youtubeIDRE.MatchString(id) {
		return nil, true, apperr.BadRequest("that YouTube link is missing a valid video id")
	}
	return &Track{
		Provider:   "youtube",
		ProviderID: id,
		URL:        "https://www.youtube.com/watch?v=" + id,
		EmbedURL:   "https://www.youtube.com/embed/" + id,
		ArtworkURL: "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg",
	}, true, nil
}

func (*YouTube) Enrich(ctx context.Context, f *Fetcher, t *Track) error {
	var oe struct {
		Title        string `json:"title"`
		AuthorName   string `json:"author_name"`
		ThumbnailURL string `json:"thumbnail_url"`
	}
	if err := f.JSON(ctx, "https://www.youtube.com/oembed?format=json&url="+url.QueryEscape(t.URL), &oe); err != nil {
		return err
	}
	t.Title = oe.Title
	// Auto-generated music channels are named "Artist - Topic".
	t.Artist = strings.TrimSuffix(oe.AuthorName, " - Topic")
	if oe.ThumbnailURL != "" {
		t.ArtworkURL = oe.ThumbnailURL
	}
	return nil
}

// AppleMusic handles music.apple.com song links.
type AppleMusic struct{}

var _ Provider = (*AppleMusic)(nil)

var (
	appleNumRE     = regexp.MustCompile(`^\d+$`)
	appleCountryRE = regexp.MustCompile(`^[a-z]{2}$`)
)

func (*AppleMusic) Name() string { return "applemusic" }

func (*AppleMusic) Parse(u *url.URL) (*Track, bool, error) {
	if u.Host != "music.apple.com" && u.Host != "geo.music.apple.com" && u.Host != "itunes.apple.com" {
		return nil, false, nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	country := "us"
	if len(parts) > 0 && appleCountryRE.MatchString(parts[0]) {
		country, parts = parts[0], parts[1:]
	}
	var trackID, albumID string
	if len(parts) >= 2 {
		last := parts[len(parts)-1]
		switch parts[0] {
		case "album":
			albumID, trackID = last, u.Query().Get("i")
		case "song":
			trackID = last
		}
	}
	if !appleNumRE.MatchString(trackID) {
		return nil, true, apperr.BadRequest("only Apple Music song links are supported (use Share > Copy Link on a song)")
	}
	t := &Track{
		Provider:   "applemusic",
		ProviderID: trackID,
		URL:        "https://music.apple.com/" + country + "/song/" + trackID,
		EmbedURL:   "https://embed.music.apple.com/" + country + "/song/" + trackID,
	}
	if appleNumRE.MatchString(albumID) {
		t.EmbedURL = "https://embed.music.apple.com/" + country + "/album/" + albumID + "?i=" + trackID
	}
	return t, true, nil
}

func (*AppleMusic) Enrich(ctx context.Context, f *Fetcher, t *Track) error {
	country, _, _ := strings.Cut(strings.TrimPrefix(t.URL, "https://music.apple.com/"), "/")
	var res struct {
		Results []struct {
			WrapperType     string `json:"wrapperType"`
			TrackName       string `json:"trackName"`
			ArtistName      string `json:"artistName"`
			ArtworkURL100   string `json:"artworkUrl100"`
			TrackTimeMillis int64  `json:"trackTimeMillis"`
			CollectionID    int64  `json:"collectionId"`
		} `json:"results"`
	}
	lookup := "https://itunes.apple.com/lookup?entity=song&id=" + t.ProviderID + "&country=" + country
	if err := f.JSON(ctx, lookup, &res); err != nil {
		return err
	}
	for _, r := range res.Results {
		if r.WrapperType != "track" {
			continue
		}
		t.Title, t.Artist, t.DurationMS = r.TrackName, r.ArtistName, r.TrackTimeMillis
		t.ArtworkURL = strings.Replace(r.ArtworkURL100, "100x100bb", "600x600bb", 1)
		if r.CollectionID > 0 && !strings.Contains(t.EmbedURL, "/album/") {
			t.EmbedURL = "https://embed.music.apple.com/" + country + "/album/" +
				strconv.FormatInt(r.CollectionID, 10) + "?i=" + t.ProviderID
		}
		return nil
	}
	return nil
}
