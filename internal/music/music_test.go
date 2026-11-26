package music

import (
	"context"
	"os"
	"testing"
)

func TestParse(t *testing.T) {
	r := NewRegistry()
	cases := []struct {
		in, provider, id, embed string
		wantErr                 bool
	}{
		{in: "https://open.spotify.com/track/4cOdK2wGLETKBW3PvgPWqT?si=abc", provider: "spotify", id: "4cOdK2wGLETKBW3PvgPWqT"},
		{in: "https://open.spotify.com/intl-de/track/4cOdK2wGLETKBW3PvgPWqT", provider: "spotify", id: "4cOdK2wGLETKBW3PvgPWqT"},
		{in: "spotify:track:4cOdK2wGLETKBW3PvgPWqT", provider: "spotify", id: "4cOdK2wGLETKBW3PvgPWqT"},
		{in: "https://open.spotify.com/album/4cOdK2wGLETKBW3PvgPWqT", wantErr: true},
		{in: "https://youtu.be/dQw4w9WgXcQ?t=10", provider: "youtube", id: "dQw4w9WgXcQ"},
		{in: "https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=x", provider: "youtube", id: "dQw4w9WgXcQ"},
		{in: "https://music.youtube.com/watch?v=dQw4w9WgXcQ", provider: "youtube", id: "dQw4w9WgXcQ"},
		{in: "https://www.youtube.com/shorts/dQw4w9WgXcQ", provider: "youtube", id: "dQw4w9WgXcQ"},
		{in: "https://music.apple.com/us/album/x/1773292758?i=1773293184", provider: "applemusic", id: "1773293184",
			embed: "https://embed.music.apple.com/us/album/1773292758?i=1773293184"},
		{in: "https://music.apple.com/gb/song/never-gonna/1773293184", provider: "applemusic", id: "1773293184",
			embed: "https://embed.music.apple.com/gb/song/1773293184"},
		{in: "https://music.apple.com/us/album/x/1773292758", wantErr: true},
		{in: "https://soundcloud.com/a/b", wantErr: true},
	}
	for _, c := range cases {
		u, err := parseURL(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		var got *Track
		for _, p := range r.providers {
			tr, ok, err := p.Parse(u)
			if !ok {
				continue
			}
			if err != nil {
				got = nil
				break
			}
			got = tr
			break
		}
		if c.wantErr {
			if got != nil {
				t.Errorf("%s: expected rejection, got %+v", c.in, got)
			}
			continue
		}
		if got == nil || got.Provider != c.provider || got.ProviderID != c.id {
			t.Errorf("%s: got %+v", c.in, got)
			continue
		}
		if c.embed != "" && got.EmbedURL != c.embed {
			t.Errorf("%s: embed %s, want %s", c.in, got.EmbedURL, c.embed)
		}
	}
}

func TestParseMeta(t *testing.T) {
	doc := `<meta property="og:title" content="Song &amp; Dance"/><meta name="music:duration" content="215" /><meta content='Artist · Album' property='og:description'>`
	m := parseMeta(doc)
	if m["og:title"] != "Song & Dance" || m["music:duration"] != "215" || m["og:description"] != "Artist · Album" {
		t.Fatalf("unexpected meta %v", m)
	}
}

// TestLiveResolve hits the real services; run with LIVE=1.
func TestLiveResolve(t *testing.T) {
	if os.Getenv("LIVE") == "" {
		t.Skip("set LIVE=1 to call Spotify, YouTube and Apple")
	}
	r := NewRegistry()
	for _, u := range []string{
		"https://open.spotify.com/track/4cOdK2wGLETKBW3PvgPWqT",
		"https://youtu.be/dQw4w9WgXcQ",
		"https://music.apple.com/us/album/never-gonna-give-you-up/1773292758?i=1773293184",
	} {
		tr, err := r.Resolve(context.Background(), u)
		if err != nil || tr.Title == "" || tr.Title == "Untitled track" || tr.Artist == "" {
			t.Errorf("%s: %+v %v", u, tr, err)
		}
	}
}
