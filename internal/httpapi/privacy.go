package httpapi

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/FizzyGalacticus/bside/internal/apperr"
)

const (
	settingPrivacyPolicy = "privacy_policy"
	maxPrivacyPolicy     = 20000
)

// defaultPrivacyPolicy describes what B-Side actually stores. Superusers can
// replace it from Admin > Site. "{site}" becomes this server's host name.
//
// Format: blank lines separate paragraphs, "# " starts a heading and "- "
// starts a bullet.
const defaultPrivacyPolicy = `B-Side at {site} is a small, privately run music league for friends. This page explains what it stores about you and why.

# What we store
- Your account: username, display name, and a securely hashed password if you set one.
- If you sign in with Google, Discord or another provider: that provider's account ID, plus the name and email address it shares, so we can recognize you next time. We never receive your password for that service, and we only ask for basic profile access.
- What you do in leagues: the songs you submit and draft, your notes, votes, comments, and league memberships.
- Your settings, such as auto-submit and whether you're hidden from search.
- Notifications, and if you turn on push notifications, the delivery address your browser gives us for them.
- A sign-in cookie that keeps you logged in. There are no advertising or tracking cookies.

# How it's used
Only to run the leagues: showing songs and results to the people in your leagues, sending notifications you've asked for, and keeping your account secure. Your email address is never shown to other players.

# Who it's shared with
Nobody. Nothing is sold, and there are no analytics or advertising services. Song links you submit are looked up with Spotify, Apple Music or YouTube to show titles and artwork, and playing a song loads that service's player in your browser, which is covered by their own privacy policies.

# Keeping and deleting your data
Your data stays until your account is deleted. To delete your account and everything tied to it, or to get a copy of your data, contact the person who runs this server. You can unlink sign-in providers yourself from Settings at any time.

# Changes
If this policy changes, the new version will be posted on this page.`

// privacyPolicy returns the site's policy text, falling back to the default.
func (s *Server) privacyPolicy(ctx context.Context) string {
	text, err := s.db.GetSetting(ctx, settingPrivacyPolicy)
	if err != nil || strings.TrimSpace(text) == "" {
		return defaultPrivacyPolicy
	}
	return text
}

// setPrivacyPolicy stores a custom policy; empty text (or the default)
// restores the built-in one.
func (s *Server) setPrivacyPolicy(ctx context.Context, text string) error {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if utf8.RuneCountInString(text) > maxPrivacyPolicy {
		return apperr.BadRequest("the privacy policy is too long")
	}
	if text == defaultPrivacyPolicy {
		text = ""
	}
	return s.db.SetSetting(ctx, settingPrivacyPolicy, text)
}

// policyBlock is one rendered piece of the policy.
type policyBlock struct {
	Heading string
	Text    string
	Items   []string
}

// parsePolicy turns the plain-text policy into headings, paragraphs and
// lists. Everything is escaped by the template, so no HTML can be injected.
func parsePolicy(text, site string) []policyBlock {
	text = strings.ReplaceAll(text, "{site}", site)
	var blocks []policyBlock
	var para []string
	flush := func() {
		if len(para) > 0 {
			blocks = append(blocks, policyBlock{Text: strings.Join(para, " ")})
			para = nil
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "# "):
			flush()
			blocks = append(blocks, policyBlock{Heading: strings.TrimSpace(line[2:])})
		case strings.HasPrefix(line, "- "):
			flush()
			item := strings.TrimSpace(line[2:])
			if n := len(blocks); n > 0 && blocks[n-1].Items != nil {
				blocks[n-1].Items = append(blocks[n-1].Items, item)
				continue
			}
			blocks = append(blocks, policyBlock{Items: []string{item}})
		default:
			para = append(para, line)
		}
	}
	flush()
	return blocks
}

func (s *Server) siteHost(r *http.Request) string {
	if u, err := url.Parse(s.cfg.BaseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return r.Host
}

var privacyTmpl = template.Must(template.New("privacy").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>B-Side privacy policy</title>
<link rel="icon" href="/icon.svg" type="image/svg+xml">
<link rel="stylesheet" href="/css/app.css">
<style>
  .policy { max-width: 42rem; margin: 0 auto; padding: 40px 16px 64px; }
  .policy-brand { display: inline-flex; align-items: center; gap: 10px; color: var(--paper); text-decoration: none; font: 800 1.2rem/1 var(--display); margin-bottom: 36px; }
  .policy-brand img { width: 28px; height: 28px; }
  .policy h2 { margin-top: 1.8em; }
  .policy p, .policy li { color: var(--paper); max-width: 68ch; }
  .policy ul { padding-left: 1.2em; margin: 0 0 1em; }
  .policy li { margin-bottom: .45em; }
  .policy footer { margin-top: 48px; padding-top: 18px; border-top: 1px solid var(--line); }
</style>
</head>
<body>
<main class="policy">
  <a class="policy-brand" href="/"><img src="/icon.svg" alt="">B-Side</a>
  <h1>Privacy policy</h1>
  {{range .Blocks}}{{if .Heading}}<h2>{{.Heading}}</h2>
  {{else if .Items}}<ul>{{range .Items}}<li>{{.}}</li>{{end}}</ul>
  {{else}}<p>{{.Text}}</p>
  {{end}}{{end}}
  <footer><a href="/">Back to B-Side</a></footer>
</main>
</body>
</html>
`))

func (s *Server) privacyPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	data := struct{ Blocks []policyBlock }{parsePolicy(s.privacyPolicy(r.Context()), s.siteHost(r))}
	if err := privacyTmpl.Execute(w, data); err != nil {
		s.log.Warn("privacy page", "err", err)
	}
}
