package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func getPage(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET %s: %d %s", url, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return string(body)
}

func TestPrivacyPage(t *testing.T) {
	ctx := context.Background()
	app, acc, _ := newTestServer(t)
	for i, name := range []string{"boss", "player"} {
		if _, err := acc.Create(ctx, name, "", "password123", i == 0); err != nil {
			t.Fatal(err)
		}
	}

	// Anyone can read the default policy without signing in.
	page := getPage(t, app.URL+"/privacy")
	if !strings.Contains(page, "<h1>Privacy policy</h1>") || !strings.Contains(page, "<h2>What we store</h2>") || !strings.Contains(page, "<li>") {
		t.Fatalf("default policy not rendered: %s", page)
	}
	if strings.Contains(page, "{site}") {
		t.Fatal("the {site} placeholder should be replaced")
	}

	// Players can't change it.
	player := login(t, app.URL, "player")
	if resp, _ := player.do("PUT", "/api/admin/settings", map[string]any{"signupsOpen": true, "passwordLogin": true, "privacyPolicy": "nope"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("players shouldn't edit the policy, got %d", resp.StatusCode)
	}

	// The superuser can, and the text is escaped.
	boss := login(t, app.URL, "boss")
	custom := "Hello friends.\n\n# Data\n- <script>alert(1)</script>\n- second"
	if resp, got := boss.do("PUT", "/api/admin/settings", map[string]any{"signupsOpen": true, "passwordLogin": true, "privacyPolicy": custom}); resp.StatusCode != http.StatusOK || got["privacyPolicy"] != custom {
		t.Fatalf("saving the policy failed: %d %v", resp.StatusCode, got)
	}
	page = getPage(t, app.URL+"/privacy")
	if !strings.Contains(page, "<p>Hello friends.</p>") || !strings.Contains(page, "<h2>Data</h2>") || !strings.Contains(page, "&lt;script&gt;") || strings.Contains(page, "<script>alert") {
		t.Fatalf("custom policy not rendered safely: %s", page)
	}

	// Saving other settings without the field keeps the policy.
	if resp, got := boss.do("PUT", "/api/admin/settings", map[string]any{"signupsOpen": false, "passwordLogin": true}); resp.StatusCode != http.StatusOK || got["privacyPolicy"] != custom {
		t.Fatalf("policy should be unchanged: %d %v", resp.StatusCode, got)
	}

	// Empty text restores the default.
	if resp, got := boss.do("PUT", "/api/admin/settings", map[string]any{"signupsOpen": true, "passwordLogin": true, "privacyPolicy": ""}); resp.StatusCode != http.StatusOK || got["privacyPolicy"] != defaultPrivacyPolicy {
		t.Fatalf("restoring the default failed: %d", resp.StatusCode)
	}
}

func TestParsePolicy(t *testing.T) {
	blocks := parsePolicy("one\ntwo\n\n# H\n- a\n- b\npara", "x.test")
	if len(blocks) != 4 || blocks[0].Text != "one two" || blocks[1].Heading != "H" || len(blocks[2].Items) != 2 || blocks[3].Text != "para" {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
}
