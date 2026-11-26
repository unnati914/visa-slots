# US Visa Slots agent

A background agent fetches US visa appointment availability from pluggable sources
for 213 posts in 160 countries and 7 visa types, regular and dropbox. It keeps the
latest picture in memory and serves it to users in microseconds. New slots are pushed
to open browsers live.

```
 sources (each polled on its own schedule, with backoff)
   mock:ais ─┐
   mock:cgi ─┼─► merger (1 goroutine) ─► immutable snapshot, all responses ─► API reads (atomic pointer, memcpy)
   -feed …  ─┘          │                 pre-encoded + pre-gzipped
                        └─► per-country diff ─► SSE hub (paced over 100 ms) ─► browsers
```

User requests never trigger a fetch. They read bytes that were encoded in advance,
so latency does not depend on how slow the visa websites are.

## Run

```sh
go build -o bin/server . && ./bin/server            # http://localhost:8080
go build -o bin/loadtest ./cmd/loadtest
./bin/loadtest -users 4000 -d 30s -think 1s          # realistic: 4000 users, each with a live stream
./bin/loadtest -users 4000 -workers 400 -think 0     # stress: 400 request loops with no think time
```

Flags: `-addr :8080`, `-mock` (adds simulated demo data, off by default), `-report-ttl 45m`, `-feed name=url` (repeatable).

## API

| Endpoint | What |
|---|---|
| `GET /api/countries` | Countries with post count, open combos, earliest date |
| `GET /api/slots?country=IN` | Every row for a country (`/api/slots` with no country returns the whole world, about 75 KB gzipped) |
| `GET /api/earliest?visa=F1/M1` | Top 100 earliest open slots worldwide (`visa` empty = all types) |
| `GET /api/sources` | Health of each source: rows, fetch time, failures |
| `GET /api/stream?country=IN` | SSE: `diff` events with changed rows for that country; without `country` you get version ticks |
| `POST /api/report` | Where the browser agent sends slots it saw |
| `GET /metrics` | Server-side latency histogram (p50/p90/p99/p99.9/max), SSE count |

Responses carry `ETag`, so a browser revalidating gets a `304`.

## Measured (MacBook, 8 cores, load generator on the same machine)

| Scenario | Throughput | Server p99 | Client p99 |
|---|---|---|---|
| 4000 users, 1 s think time, 4000 live SSE streams | 3,990 req/s, 0 errors | **0.03 ms** | **1.7 ms** |
| Stress: 4000 SSE + 400 request loops with no pause | 25,000 req/s, 0 errors | **0.09 ms** | load generator saturated the CPU |

"Server p99" is from handler start to response written. A real user also pays the
network round trip to the server, roughly 20 to 200 ms depending on distance. No server
design removes that, so deploy close to users or behind a CDN if that matters.

Two fixes brought the client p99 down from 27 ms to 1.7 ms:
1. **Per-country streams.** A viewer gets only its own country's changes, not the worldwide diff.
2. **Paced broadcast.** Updates go out in 16 batches over about 100 ms, so 4000 sockets don't wake in the same instant.

## Real data: the browser agent (extension/)

Live US visa slots are only visible inside a logged-in visa account. The agent is a
Chrome extension that runs in **your own logged-in session**. It never logs in or solves
CAPTCHAs by itself, and it sends **no requests of its own** to the visa site. When you pick a
consulate on your visa page, the page loads that consulate's calendar; the agent:

1. Reads those dates from the page's own response (ais.usvisa-info.com or usvisascheduling.com).
2. Sends them to `POST /api/report`. They show up live on the dashboard and the Slot Desk.
3. Shows a Chrome alert when a date opens earlier than before, or earlier than your target date.

Earlier versions picked every consulate in turn every few minutes. On usvisascheduling.com that
tripped Cloudflare's rate limit (error 1015) within two rounds, so automatic checking was removed.
Coverage comes from many people checking their own accounts, not one browser checking often.

**Install:** open `chrome://extensions` → turn on Developer mode → Load unpacked → pick the
`extension` folder. Click the icon and set your visa type, appointment type and target date.
For usvisascheduling.com also set the country, since its URL doesn't include one. Then check your
visa account as usual; the dates you see are shared.

**Limits:**
- One account only sees its own country and visa category. More people running the agent
  means more coverage. Slots nobody re-checks within 45 minutes (`-report-ttl`) drop off.
- Visa sites do lock accounts that refresh too often. Keep the interval at 10 minutes or more.
  The agent stops and alerts you if you get signed out.
- `/api/report` is public, so anyone could post fake dates. Inputs are validated (known country,
  city and visa type; future dates only) and each IP is rate-limited. Before opening this to the
  public, add per-user tokens.

## Adding a real source

The mock sources simulate two booking systems. To add a real one, either:

- **Without code:** run a separate scraper or collector that serves `{"rows":[{"cc","country","city","visa","cat","dates":[...],"open"}]}`
  and pass `-feed mysource=https://…`.
- **In code:** implement `Source` (`Name`, `Interval`, `Fetch`) in `sources.go` and register it in `main.go`.
  `Fetch` must return the full current picture, because rows a source stops returning are removed.

Before scraping the official booking sites (ais.usvisa-info.com, usvisascheduling.com):
they require a login, use CAPTCHAs, and their terms forbid automated access. Accounts that
poll them can get locked. Safer options are crowdsourced reports (users or a browser
extension submit what they see) or a data partner.

## Crowdsourced: extension + Telegram + phone app

All three feed the same pool (`POST /api/report` or the bot) and get alerts from the same watch list.

| Channel | How data comes in | Trust |
|---|---|---|
| Chrome extension | Reads the calendar in the user's own visa account | Confirmed at once (official site data) |
| Telegram bot | `/report Mumbai F1 3 Dec` | Confirmed when a 2nd person reports the same post |
| Phone app (PWA) | Report tab | Same as Telegram (one vote per IP) |

Alerts fire only for confirmed rows: new opening, or an earlier date than last alerted.

### Telegram bot
1. In Telegram, message **@BotFather** → `/newbot` → copy the token.
2. Locally: `TELEGRAM_BOT_TOKEN=... ./bin/server`
   On Fly: `fly secrets set TELEGRAM_BOT_TOKEN=...`
Commands: `/watch` (guided with buttons), `/slots India`, `/report Mumbai F1 3 Dec`, `/mine`, `/stop`.
The web app's Alerts tab shows an "Open in Telegram" button that pre-fills the alert.

### Phone app
The site is an installable app (manifest + service worker + Web Push). Android/desktop: "Install".
iPhone: Share → Add to Home Screen, then turn on alerts (iOS 16.4+). Push keys are made on first start in `data/`.

### Deploy (Fly)
```
fly auth login
fly launch --no-deploy --copy-config    # first time only
fly volumes create visa_data --region bom --size 1
fly secrets set TELEGRAM_BOT_TOKEN=...  # optional
fly deploy
```
