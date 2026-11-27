# B-Side

Self-hosted music leagues for you and your friends. Each round has a theme.
Players submit songs from Spotify, Apple Music or YouTube, everyone listens to
the anonymous playlist in one place and hands out points, and the results come
out when voting closes.

B-Side is a single statically linked Go binary with the whole UI embedded.
It stores data in SQLite (the default), PostgreSQL or MySQL/MariaDB.

## Features

- **Accounts**: anyone can sign up, or you can turn sign-ups off. The first
  account created becomes the **superuser**, who can manage every user, league,
  round, song and comment.
- **Sign in with Google, Discord or any OpenID Connect server** (Authentik,
  Authelia, Keycloak, ...), alongside or instead of passwords. See
  [Sign-in providers](#sign-in-providers).
- **Leagues**: title and theme, songs per player, a points budget per voter and
  a cap per song, submission and voting windows, an optional break between
  rounds, and either a fixed number of rounds or an **indefinite** league.
- **Rounds** can be edited, added, deleted and **reordered with drag and drop**
  (the list auto-scrolls while you drag). Changing the order reschedules the
  dates of later rounds.
- **Pushing deadlines**: hosts can push either deadline back or move it up by
  any number of minutes, hours or days. Later rounds shift to match. Hosts can
  also close a phase early.
- **Moving on early**: voting never starts on its own before the deadline.
  Once everyone has submitted, hosts get a notification and a "Start voting
  now" button to confirm it. Results can show automatically once every voter
  is done (a league setting); if that's off, hosts get a "Show results now"
  button instead. When the next round
  is waiting on a scheduled break, hosts can start it right away.
- **Skipping a round**: players who are busy can sit a round out (even before
  it opens). They don't submit or vote that round, get no reminders, and nobody
  waits on them. They can still listen and comment, and can rejoin any time
  before submissions close.
- **Public leagues** show up in a searchable Discover page, and players can ask
  to join. Hosts invite people by searching for their username or name.
  Hosts can stop taking join requests (the league stays public and invites
  still work) and choose what visitors can see: the players list, standings,
  results and playlists of finished rounds, and comments on songs (hidden by
  default).
- **Round ideas and copying**: hosts can browse a built-in library of round
  themes, or copy rounds from any league they can see, when creating a league
  or later from its Rounds tab. Copied rounds use the new league's windows.
- **No limits** on how many leagues someone can join or host.
- **Private players**: anyone can hide themselves from player search in
  Settings. Hosts can still invite them by exact username, and they get the
  invite notification as usual.
- **A single player** plays Spotify, YouTube and Apple Music songs in order.
  Spotify and YouTube automatically move on to the next song. Listeners can
  drag songs to change their own play order.
- **Anonymous voting**: nobody sees who submitted a song until the results are
  in (hosts can turn this off). Players can't vote for their own songs.
  Optionally, players who submit but don't vote score zero for the round.
- **Only full participants vote**: a player can vote in a round only if they
  submitted every song the round asks for. Everyone in the league can still
  listen to the playlist and comment.
- **No guessing from timing**: songs stay hidden until voting opens. At that
  moment the playlist is shuffled with a cryptographically random order that
  everyone shares. Songs use random IDs, submission times are never sent to
  other players, and "who has submitted / voted" lists are alphabetical.
- **Live vote counts**: during voting everyone sees how many votes each song
  has. Point totals and who voted for what are revealed with the results.
- **Drafts and auto-submit**: song picks (link, note and title/artist fixes)
  save as private drafts while you type, even before a round opens. Drag
  drafts to set their priority and submit any of them with one click. With
  **auto-submit** turned on (per player, in Settings or on the round page), your
  top drafts are submitted when submissions close, but only if they cover every
  song the round needs; otherwise nothing is submitted and you're notified.
  Players whose drafts are lined up count as "done" for moving on early, and
  the round page shows who has submitted, who is auto-submitting and who is
  still picking.
- **Ballot drafts**: points save as a private draft with every change. If a
  voter never submits their ballot, their draft is submitted as-is when
  voting closes, even if it doesn't use every point. A submitted ballot always
  wins over later unsubmitted changes, and drafts don't count toward live vote
  counts until they're published.
- **Comments** on any song while voting is open or after the results. Each
  comment can show right away (anonymously while the round is anonymous) or
  only once the results are in.
- **Notifications** appear in the app and as Web Push notifications on phones
  and desktops. They go out when rounds open, before deadlines, when deadlines
  move, when results are in, and for invites and join requests. Hosts and the
  superuser can also send their own messages.
- **Privacy policy** at `/privacy`, readable without signing in, for sign-in
  providers that ask for one. It ships with a default describing what B-Side
  stores; the superuser can rewrite it under Admin > Site.
- **Stats** for each player: leagues, rounds, points, votes received, 1st/2nd/3rd
  place finishes in rounds and in leagues, best song, biggest fans, and a
  breakdown by league and round.

## Install

- **Docker:** `docker pull ghcr.io/fizzygalacticus/bside:latest` (linux/amd64 and linux/arm64).
- **Binaries:** download the archive for your OS from
  [Releases](https://github.com/FizzyGalacticus/bside/releases) and run
  `bside serve`. Builds are available for Linux (amd64, arm64, armv7), macOS
  (Intel and Apple Silicon) and Windows (amd64, arm64). The macOS binaries
  aren't signed, so clear the quarantine flag once with
  `xattr -d com.apple.quarantine ./bside`.
- **From source:** `go install github.com/FizzyGalacticus/bside/cmd/bside@latest`

## Quick start

```sh
task run            # builds bin/bside and serves http://localhost:8080 with ./bside.db
```

Open http://localhost:8080 and create an account. The first account becomes the superuser.

Other tasks (`task --list`):

| Task | What it does |
| --- | --- |
| `task build` | Build the static binary into `bin/` |
| `task dev` | Run from source with debug logging |
| `task test` | Unit and integration tests (SQLite) |
| `task test:postgres` / `task test:mysql` | Integration tests against a throwaway PostgreSQL or MariaDB container |
| `task lint` | gofmt, go vet and a JS syntax check |
| `task docker:build` / `task docker:run` | Build and run the scratch image |
| `task tidy` | Tidy `go.mod` and `go.sum` |

## Configuration

Every setting is a flag on `bside serve` or a `BSIDE_*` environment variable.

| Variable | Default | Notes |
| --- | --- | --- |
| `BSIDE_ADDR` | `:8080` | Listen address |
| `BSIDE_DB_DRIVER` | `sqlite` | `sqlite`, `postgres` or `mysql` (also used for MariaDB) |
| `BSIDE_DB_DSN` | `bside.db` | SQLite file path, `postgres://user:pass@host/db?sslmode=disable`, or `user:pass@tcp(host:3306)/db` |
| `BSIDE_BASE_URL` | | Public URL, e.g. `https://bside.example.com`. When it's `https://`, cookies are marked Secure. |
| `BSIDE_PUSH_SUBJECT` | base URL | Contact (`mailto:` or `https:`) sent to push services |
| `BSIDE_ADMIN_USERNAME` / `BSIDE_ADMIN_PASSWORD` | | Optional: at startup, create this superuser (or reset its password) |
| `BSIDE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `BSIDE_GOOGLE_CLIENT_ID` / `BSIDE_GOOGLE_CLIENT_SECRET` | | Enables "Sign in with Google" |
| `BSIDE_DISCORD_CLIENT_ID` / `BSIDE_DISCORD_CLIENT_SECRET` | | Enables "Sign in with Discord" |
| `BSIDE_OIDC_ISSUER` / `BSIDE_OIDC_CLIENT_ID` / `BSIDE_OIDC_CLIENT_SECRET` | | Enables a generic OpenID Connect provider |
| `BSIDE_OIDC_NAME` | `Single sign-on` | Button label for the OpenID Connect provider, e.g. `Authentik` |
| `BSIDE_OIDC_SCOPES` | `openid profile email` | Scopes requested from the OpenID Connect provider |

The schema is created and migrated automatically on startup.

## Sign-in providers

Each provider needs `BSIDE_BASE_URL` set to your public `https://` URL and an
app registered with the provider. Register this **redirect URI** (also shown
on Admin > Site, and in the startup log):

```
https://<your bside domain>/api/auth/oauth/<google|discord|oidc>/callback
```

**Google**

1. In the [Google Cloud console](https://console.cloud.google.com/apis/credentials),
   create a project, set up the OAuth consent screen (External, with the
   `openid`, `email` and `profile` scopes), and publish it. These basic scopes
   don't need Google's review; in "Testing" mode only listed test users can
   sign in. Publishing needs the **Branding** page filled in: app name,
   support email, home page (`https://<your bside domain>`), privacy policy
   link (`https://<your bside domain>/privacy`, built in), your domain under
   authorized domains, and a developer contact email.
2. Create an **OAuth client ID** of type *Web application* and add the
   redirect URI above.
3. Set `BSIDE_GOOGLE_CLIENT_ID` and `BSIDE_GOOGLE_CLIENT_SECRET`.

**Discord**

1. In the [Discord developer portal](https://discord.com/developers/applications),
   create an application and open **OAuth2**.
2. Add the redirect URI above and copy the client ID and secret.
3. Set `BSIDE_DISCORD_CLIENT_ID` and `BSIDE_DISCORD_CLIENT_SECRET`.

**Generic OpenID Connect** (Authentik, Authelia, Keycloak, Zitadel, ...)

1. Create an OAuth2/OpenID client (confidential, authorization code flow) with
   the redirect URI above.
2. Set `BSIDE_OIDC_ISSUER` to the issuer URL (the part before
   `/.well-known/openid-configuration`), plus `BSIDE_OIDC_CLIENT_ID`,
   `BSIDE_OIDC_CLIENT_SECRET` and a button label in `BSIDE_OIDC_NAME`.

How it behaves:

- The first time someone signs in with a provider, they pick a B-Side username
  and get an account without a password (they can add one later in Settings).
  This follows the sign-up policy: with sign-ups closed, only accounts that
  already exist can sign in.
- Existing users connect providers under **Settings > Connected accounts**.
  Accounts are **never** linked automatically by matching email addresses,
  since that would let anyone who controls an email at one provider take over
  an account.
- Nobody can disconnect their last way of signing in. The superuser can see
  and remove any user's connected sign-ins (Admin > Users > Sign-ins).
- Admin > Site can turn individual providers off, or turn off password sign-in
  for everyone except superusers.

## Docker

The image is built `FROM scratch`. It contains only the binary, CA certificates
(used to fetch song metadata) and an empty `/data` directory, and it runs as a
non-root user. It's about 17 MB.

```sh
docker run -d -p 8080:8080 -v bside-data:/data \
  -e BSIDE_BASE_URL=https://bside.example.com ghcr.io/fizzygalacticus/bside:latest
```

With PostgreSQL:

```yaml
services:
  bside:
    image: ghcr.io/fizzygalacticus/bside:latest
    ports: ["8080:8080"]
    environment:
      BSIDE_DB_DRIVER: postgres
      BSIDE_DB_DSN: postgres://bside:secret@db/bside?sslmode=disable
      BSIDE_BASE_URL: https://bside.example.com
    depends_on: [db]
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_USER: bside
      POSTGRES_PASSWORD: secret
      POSTGRES_DB: bside
    volumes: [pg:/var/lib/postgresql/data]
volumes:
  pg:
```

The image has no shell, but the binary includes some admin commands:

```sh
docker exec bside /bside healthcheck                 # used by HEALTHCHECK
docker exec -e BSIDE_PASSWORD=newpass123 bside /bside user set-password alice
docker exec bside /bside user promote alice          # make a superuser
```

### Behind a reverse proxy

Web Push only works over HTTPS. That's no problem behind a TLS-terminating
proxy (Caddy, Traefik, nginx, ...). Set `BSIDE_BASE_URL` to the public
`https://` URL and forward `X-Forwarded-For` / `X-Forwarded-Proto` as usual. The
login and sign-up rate limits use the first `X-Forwarded-For` address, so don't
expose the container port directly to the internet.

On iPhone and iPad, notifications only work once the site has been added to
the Home Screen (Share, then Add to Home Screen) and opened from there. Apple
requires this.

## CI and releases

`.github/workflows/ci.yml` runs gofmt, go vet, a JS syntax check and the full
test suite against SQLite, PostgreSQL and MariaDB on every pull request and
every push to `master`. When a push to `master` passes, it also:

- publishes `ghcr.io/fizzygalacticus/bside` with the tags `latest`, the
  version (e.g. `0.1.42`) and `sha-<commit>`, for linux/amd64 and linux/arm64;
- creates a GitHub release `v0.1.42` with archives for every platform and a
  `checksums.txt`.

The version is the contents of `VERSION` (major.minor) plus the workflow run
number as the patch. Edit `VERSION` to bump the major or minor version.

## How playback works (and its limits)

| Service | Embed | Moves to the next song automatically? |
| --- | --- | --- |
| Spotify | Spotify iFrame API | Yes, using its playback updates |
| YouTube | YouTube IFrame API | Yes, when the video ends |
| Apple Music | `embed.music.apple.com` iframe | **No.** Apple's embed doesn't report playback events (that needs MusicKit JS and a paid developer token). The dock offers a "go to the next song when this one would end" timer based on the track length instead. |

Listeners only hear full tracks if they're signed in to that service in the same
browser. Otherwise Spotify and Apple Music play 30-second previews. Browsers
also block autoplay until the page has been clicked once, so the first song
always needs a click.

### Adding a service

1. Implement `music.Provider` (`Name`, `Parse`, `Enrich`) in `internal/music`
   and register it in `NewRegistry`.
2. Optionally add a player adapter to `ADAPTERS` in `web/static/js/player.js`.
   Without one, the song plays in a plain iframe of its `embedUrl` and
   listeners press Next themselves.

## Project layout

```
cmd/bside        entry point and CLI subcommands
internal/store      DB connection, dialect handling, migrations
internal/accounts   users, passwords (bcrypt), sessions, linked sign-ins
internal/sso        Google / Discord / OpenID Connect sign-in
internal/ideas      built-in library of round themes
internal/leagues    leagues, rounds, scheduling, voting, scoring, stats
internal/music      Spotify / YouTube / Apple Music link parsing and metadata
internal/notify     in-app notifications and push fan-out
internal/webpush    VAPID + RFC 8291 payload encryption (stdlib only)
internal/httpapi    JSON API, auth, CSRF and static file serving
web/static          the UI: plain HTML, CSS and ES modules, no build step
```

The only vendored front-end library is [SortableJS](https://github.com/SortableJS/Sortable)
(MIT), used for drag and drop. The display font is Bricolage Grotesque (OFL).

## Notes

- Scores only count once a round has finished. Ties share a place (1, 1, 3).
  League standings are the sum of round scores. League placements count toward
  stats once the league finishes.
- Round deadlines are checked every 30 seconds, and immediately after any
  submission or vote. Run a single instance; the scheduler isn't meant to run
  in several replicas at once.
- There's no email, so there's no self-service password reset. The superuser
  can reset passwords from the Admin page or with `bside user set-password`.
- Third-party assets (the Bricolage Grotesque font and SortableJS) and their
  licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
