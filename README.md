<p align="center">
  <img src="docs/logo.svg" alt="Catalyst" width="320">
</p>

<h1 align="center">ledger-backend</h1>

<p align="center">
  The Go API behind Catalyst, a personal finance app: accounts, cards, transactions, EMIs, investments, budgets, a vehicle garage and an AI copilot.
</p>.

---

## What it does

- **Parses bank SMS into transactions.** [ledger-api](../ledger-api) stores raw messages in Postgres. This service checks for new ones every 30 seconds, asks an LLM to extract the amount, vendor and category, and files them as transactions.
- **Tracks the whole picture.** Accounts, credit cards, EMIs and loans, mutual funds, stocks, mandates, debts, budgets and net-worth snapshots.
- **Looks after you.** A copilot runs rules every 15 minutes and raises nudges. It also does price alerts, vehicle paper reminders and push notifications (Web Push).
- **Answers questions.** The dashboard chat uses an LLM over your own data.
- **One backend, one database, many people.** The signed-in session picks the user, and every query is limited to that user's rows.

## Stack

| | |
|---|---|
| Language | Go 1.26, standard library `net/http` |
| Database | Postgres (Neon works), pgx v5, schema `ledger` |
| LLM | Gemini (parsing and chat), via an OpenAI-style client in `internal/nim` |
| Market data | Yahoo chart API (stocks), mutual fund NAVs |
| Files | S3 (vehicle papers and photos), optional |
| Push | Web Push with VAPID keys |

## Layout

```
cmd/
  backend/      the server (this is what runs in production)
  importcard/   one-off: import card data from an old database
  importstmt/   one-off: import bank statements
  mongo2pg/     one-off: copy an old MongoDB install into Postgres
  vapidgen/     prints a fresh VAPID key pair
internal/
  db/           connection pool, per-user handle, numbered migrations
  middleware/   API key check and the per-person router
  module/<x>/   one folder per feature: model, service, controller, routes
  nim/          LLM client
  httpx/        JSON helpers
docs/           README assets
```

Every module follows the same shape: `Service` (logic and SQL), `Controller` (HTTP), `RegisterRoutes`. They are wired in `build()` in [cmd/backend/main.go](cmd/backend/main.go), once per person.

## Quick start

```bash
cp .env.example .env     # or create .env by hand, see below
go run ./cmd/backend
```

The server listens on `:$PORT`, and every route lives under `/finance/api`, for example `http://localhost:8081/finance/api/dashboard`.

Tests:

```bash
go test ./...
DATABASE_TEST_URL=<throwaway Postgres> go test -p 1 ./...   # also runs the integration tests; never point it at live data
```

## Configuration

Settings come from the environment, and a `.env` file in the working directory is loaded if present (real environment variables win).

### People

People are rows of `ledger.users`. The server creates the table on its first start (and exits, because it is empty). Add a row, restart (the same after any later change to the table), then give the person a password sign-in:

```bash
go run ./cmd/setlogin -user me -email me@example.com
```

Passwords are kept as bcrypt hashes on the person's row (`email`, `password_hash`) and sessions in `ledger.sessions` (only a sha256 of each token is stored), all in `DATABASE_URL`. There is no sign-up: a row without a password cannot sign in. Running `setlogin` again changes the password and signs that person out everywhere. A session lasts 7 days. To run it against a database on a server, open a tunnel first (`ssh -L 5433:127.0.0.1:5432 <host>`) and point `DATABASE_URL` at `localhost:5433`.

```sql
INSERT INTO ledger.users (name, holder, ingest_key_hash)
VALUES ('me', 'NAME ON BANK ACCOUNT', sha256(convert_to('<phone ingest key>', 'UTF8')));
```

| Column | Meaning |
|---|---|
| `name` | The username to sign in with |
| `email`, `password_hash` | Their sign-in, set by `cmd/setlogin`. A NULL `password_hash` means they cannot sign in |
| `auth_user_id` | Unused since Neon Auth was dropped; safe to drop |
| `ingest_key_hash` | sha256 of the key the phone sends to `ledger-api` |
| `planner_id` | The id the planner stores for them (paid by, assignee) |
| `holder` | Name on their bank accounts, so moves between own accounts read as transfers |
| `parse_hint` | Optional extra SMS-parsing rules for the LLM |

### Shared

| Variable | Required | Meaning |
|---|---|---|
| `DATABASE_URL` | yes | Postgres connection string for the app's data. The server waits for the database at start instead of exiting |
| `INGEST_TOKEN` | for SMS ingest | Shared secret ledger-api sends in `X-Ingest-Token` to `POST /internal/raw-messages`. Unset: that endpoint answers 503 |
| `SLEEP_WHEN_IDLE` | no | `1` only on a database billed by awake time (Neon): background jobs then run only while the app is in use |
| `PORT` | yes | HTTP port (the Dockerfile exposes 8081) |
| `GEMINI_MIN_GAP_SECONDS` | no | Spacing between Gemini parse calls (default 6, decimals allowed). Lower it only if your Gemini rate limit allows |
| `KRUTRIM_API_KEY` | no | run parsing and chat on Krutrim instead of Gemini. `KRUTRIM_MODEL` (parsing, default `gpt-oss-20b`), `KRUTRIM_CHAT_MODEL` (chat, default `gpt-oss-120b`), `KRUTRIM_MIN_GAP_SECONDS` (parse spacing, default 6) |
| `GEMINI_API_KEY`, `GEMINI_MODEL` | unless `KRUTRIM_API_KEY` is set | LLM used to parse messages into transactions and for dashboard chat |
| `VAPID_PUBLIC_KEY`, `VAPID_PRIVATE_KEY`, `VAPID_SUBJECT` | for push | Generate with `go run ./cmd/vapidgen` |
| `MONGODB_URI`, `MONGODB_DB` | for the planner | The wedding planner database (`MONGODB_DB` defaults to `wedding`). Without it the planner pages other than its dashboard answer 503 |
| `S3_BUCKET`, `AWS_REGION` | for uploads | Without a bucket, file uploads answer 503 |
| `S3_BUCKET_WEDDING` | for wedding receipts | Bucket the receipts upload to straight from the browser, so it needs a CORS rule allowing `PUT` from the frontend's origin. The server's AWS identity needs get, put and delete on `receipts/*` |
| `CLOUDWATCH_LOG_GROUP`, `AWS_REGION` | no | Also send logs to this CloudWatch log group (see [Logging](#logging)) |
| `YAHOO_CHART_URL` | no | Override the stock price source |
| `INFLATION_PCT` | no | Inflation used in projections |

Example `.env` (values are placeholders):

```env
PORT=8081
GEMINI_API_KEY=...
GEMINI_MODEL=gemini-2.5-flash

DATABASE_URL=postgres://<user>:<password>@<host>/<database>?sslmode=require
INGEST_TOKEN=<long random string>
```

> Never commit real keys or passwords. If a secret has been shared or committed, rotate it.

## API

`POST /auth/login` `{login, password}` (username or email) returns `{token}`; `POST /auth/logout` ends it. Every other route needs `Authorization: Bearer <token>`, or the server answers `401`. `GET /household` gives each person's totals. The paths below are relative to `/finance/api`.

| Area | Routes |
|---|---|
| Dashboard | `GET /dashboard`, `/dashboard/networth`, `/dashboard/daily`, `/dashboard/advice`, `/dashboard/chats`; `POST /dashboard/chat` |
| Transactions | `GET/POST /transactions`, `PATCH/DELETE /transactions/{id}`, `POST /transactions/search`, `GET /summary` |
| Raw messages | `GET /raw-transactions/unparsed`, `POST /raw-transactions/{id}/parse` |
| Accounts | `GET/POST /accounts`, `GET/PATCH /accounts/{id}` |
| Cards | `GET/POST /cards`, `PATCH /cards/{id}`, `/cards/{id}/activity`, `/cards/{id}/payments` |
| Categories, vendors | `/categories`, `/vendors` (list, create, patch, search, aliases, merge) |
| EMIs and debts | `/emis` (schedule, impact, payoff, payments, rates, balance), `/debts` |
| Investments | `/funds` (SIPs, exit, re-enter, refresh), `/stocks`, `/portfolio` (income, target), `/alerts` |
| Planning | `/budgets`, `/mandates`, `/profile`, `/views`, `/snapshots` |
| Copilot | `/copilot` (nudges, wants, mode, mutes, check), `/insights` |
| Reminders | `/jogger` (lists, push subscribe, test, unsubscribe) |
| Garage | `/vehicles` (logs, files) |
| Statements | `POST /statements/import` (see [Statement import](#statement-import)) |
| Maintenance | `POST /maintenance/purge` |

Routes are registered in each module's `RegisterRoutes`, so that is the source of truth.

## Background jobs (per person)

| Job | How often |
|---|---|
| Parse new raw messages | checked every 30 s, plus a catch-up on start |
| Copilot rules | every 15 min and after each parsed message |
| Net-worth snapshot | every 15 min |
| Price alerts | every 5 min |
| Reminder / push check | every 30 s |
| Vehicle paper reminders | hourly |
| Delete raw messages older than 5 days | hourly (transactions stay) |

## Logging

With `CLOUDWATCH_LOG_GROUP` set, the server also sends JSON events to that log group, in one stream per ISO week (`backend-2026-W49`). Create the group first and set its retention there. The AWS identity needs `logs:CreateLogStream` and `logs:PutLogEvents` on it.

| `type` | What |
|---|---|
| `log` | Every log line |
| `request` | Method, path, query, headers, status, time taken, request and response bodies |
| `outbound` | Calls to other services: host, status, time to response headers |
| `postgres` | Database queries and how long they took |
| `worker` | Each background job run and how long it took |
| `runtime` | Once a minute: memory and heap, goroutines, threads, GC and scheduler metrics |

Request and response bodies contain **everyone's financial data** (first 32 KB of each, JSON and text only), so limit who can read the group. API keys, auth and cookie headers, and JSON fields such as `token`, `password` and push subscription keys are redacted. A Go crash (unrecovered panic in a background job) is printed to stderr only.

In CloudWatch Logs Insights, for example, the slowest routes:

```
filter type = "request" | stats avg(duration_ms), max(duration_ms), count() by method, path | sort by `avg(duration_ms)` desc
```

## SMS parsing

Messages in a known format (Federal, HDFC, Union and Kotak UPI alerts) are read by the rules in [`internal/module/transactions/rules.go`](internal/module/transactions/rules.go), with no LLM call. Everything else goes to the LLM, as do payees a format alone cannot classify (card bills, loans, pay later, names close to the holder's) and every message of a person with a `_PARSE_HINT`. Rule-read transactions have `model: "rules"` and no suggested category.

## Statement import

`POST /statements/import` takes a multipart form:

| Field | Meaning |
|---|---|
| `account_id` | The account the statements belong to. Its bank picks the layout: HDFC (app or net banking), Kotak or Union Bank |
| `files` | Up to 12 statements, PDF or the text taken from one (10 MB each, 30 MB in all) |
| `password` | Optional, for protected PDFs |
| `apply` | `true` saves. Anything else only reports what would be added |

Files are read in parallel. Every row is checked against the statement's running balance, rows already recorded (SMS, manual or an earlier import) are skipped, and the rest are saved in one database transaction. Nothing is edited or deleted, and if one file cannot be read nothing is saved. PDFs need `pdftotext` (poppler-utils; the Docker image has it).

## Docker

```bash
docker build -t ledger-backend .
docker run --env-file .env -p 8081:8081 ledger-backend
```

The image is a small static binary on Alpine and runs as a non-root user. Settings come from the environment at run time and are never baked in.

## Deploying

- Set `DATABASE_URL` and `INGEST_TOKEN`. The server applies pending migrations at startup; an unreachable database is waited for (retry, 1 s growing to 30 s), not a crash.
- On the EC2 host, [deploy/run.sh](deploy/run.sh) runs the container on network `appnet` (where Postgres `pg` lives) with the port bound to `127.0.0.1:8081`, reading its settings from `/etc/finance/backend.env` (template: [deploy/backend.env.example](deploy/backend.env.example)).
- ledger-api calls `POST /finance/api/internal/raw-messages` (also served at `/internal/raw-messages`) over HTTPS, so the nginx rule for `/finance/api` already covers it.
- The phone can skip the forwarder: `POST /finance/api/raw-transactions` with its own key in `X-API-Key` and `{"message", "lat", "lng"}`. The same text within 2 minutes is stored once.
- `go run ./cmd/backfillraw` copies pending SMS left in the old database (`OLD_NEON_URL`) into `DATABASE_URL`; add `-apply` to write.
- Put a reverse proxy (nginx) in front and forward to `127.0.0.1:$PORT`.
- A **502 from nginx** means the process is not running or the port does not match. Check `ss -ltnp | grep <PORT>` and the process logs. A missing variable or an unreachable database stops the server at startup with a clear message.

## Moving from MongoDB

With the old `<NAME>_SECRET`, `<NAME>_MONGODB_URI`, `<NAME>_MONGODB_DB`, `<NAME>_HOLDER` and `<NAME>_PARSE_HINT` still in `.env`:

```bash
DATABASE_URL=postgres://... go run ./cmd/mongo2pg
```

It only reads MongoDB, creates the users (each `<NAME>_SECRET` becomes the phone ingest key), fills the tables in one transaction and checks counts and money totals. Run it at cutover, after MongoDB stops receiving writes. Once the tables hold rows it needs `-replace`, which discards whatever was written to Postgres since.

## Related

- `finance-frontend`: the Next.js app. It signs people in with a username or email and a password, then calls this API with their session.
- `ledger-api`: receives the SMS and writes raw messages for this service to parse.

## What the app notices by itself

`internal/module/findings` runs hourly and after new messages are parsed. Code detects issues, predictions, suggestions and questions
(unknown payees, double charges, dearer or untracked bills, budget and cash forecasts, card bills, old debts, spare cash) and writes every
figure. The chat model then guesses categories, adds advice and writes a daily briefing; AI text containing a figure that is not in the
facts is dropped. Payee names and amounts are sent to the model. The web app shows them above each page (`GET /findings`).
