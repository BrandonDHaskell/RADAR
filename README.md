# RADAR

**R**ole **A**ggregation, **D**iscovery, **A**ssessment, and **R**anking

A single-user job-search engine. RADAR pulls postings from public ATS job-board APIs, ranks them against your verified profile using semantic embeddings and an LLM fit verdict, and drives a weekly application routine through a CLI, a local web UI for reviewing jobs, tracking applications and keeping contacts, and a Markdown or HTML digest. Everything runs on your own computer; there is no hosted component.

## Why

Running a targeted job search across many companies means visiting many separate career pages. RADAR consolidates that: it fetches postings from a curated set of companies, scores each one honestly against your actual background, and surfaces only the postings worth your time.

Honesty is a hard requirement, not a nice-to-have. The LLM fit verdict is instructed to assess fit against your verified profile only, never to invent or inflate qualifications, and to prefer a defensible `skip` over an optimistic `pursue`.

## Status

RADAR is built in phases; each phase is independently useful. Current state:

| Phase | What | Status |
| --- | --- | --- |
| 0 | Scaffold: CLI skeleton, config, Postgres, migrations | Done |
| 1 | Schema and company CRUD (`company add\|list\|confirm\|archive`) | Done |
| 2 | Greenhouse adapter, `sync` (fetch, dedup, expire) | Done |
| 3 | Profile loading and embeddings (Voyage AI) | Done |
| 4 | Fit scoring: semantic similarity + LLM verdict (Claude) | Done |
| 4.5 | Consolidated matching pipeline: Stage 0 screening, top-K verdict gating, profile hashing | Done |
| 5 | Digest: Markdown and HTML | Done |
| 6 | Lever, Ashby, Workable adapters (later extended with Dayforce) | Done |
| 7 | Application tracking (`apply`, `applications`, `log`, `followups`, `close`, `contact`) | Done |
| 8 | Background service (`serve`) | Not started (stub only) |
| 9 | Discovery (`discover`, Built In SF, best-effort) | Not started (stub only) |
| 10 | Local web UI (`web`) | Done |

Run `radar --help` for the full command list; commands not yet implemented say so when invoked.

## Architecture

Single Go binary: one-shot CLI commands, a local web UI (`web`), and a future `serve` daemon that runs the same operations on a schedule. Domain logic lives in `internal/` and has no dependency on the CLI, so the web UI shares it.

```
cmd/radar/       CLI (Cobra), thin adapter over internal/
internal/
  config/        config.yaml + env secrets loading
  store/         Postgres access (pgx), migrations, queries (including applications, correspondence, contacts)
  ingest/        Fetcher interface + one adapter per ATS (Greenhouse, Lever, Ashby, Workable, Dayforce)
  normalize/     canonical key + content hash for dedup and change detection
  dedup/         upsert + expiry orchestration
  embed/         embedding provider interface + Voyage AI implementation
  llm/           LLM provider interface + Claude implementation
  match/         profile loading, the staged evaluation pipeline, LLM prompts
  digest/        Markdown/HTML rendering
  web/           local web UI: handlers, page templates, styles and script
  discover/      company discovery (Phase 9)
  schedule/      cron wiring for serve mode (Phase 8)
migrations/      SQL migrations, embedded into the binary
templates/       digest templates, embedded into the binary
```

Postgres 16+ with `pgvector` is the only external dependency besides the embedding and LLM APIs. `docker-compose.yml` runs it locally.

### Evaluation pipeline

`radar sync` fetches per company, then runs one corpus-wide evaluation pass over every confirmed board's postings together, so the profile is embedded once per run and ranking is global rather than per company:

1. **Screen** (free, deterministic): title exclusions (`preferences.title_exclusions` in `profile.json`, case-insensitive whole-phrase match) and a location filter, both biased toward false positives passing through rather than hiding a real match. Excluded postings never reach embedding or the LLM. Review what got excluded with `radar excluded`; there is no un-exclude command, correct a wrong exclusion by editing `profile.json`. A `Remote (US)` entry in `preferences.locations` also excludes postings whose every listed location is recognizably outside the US (reason `location:outside-us`); unclear locations such as `Remote` still pass. Use plain `Remote` to accept remote work in any country. No other country is supported as a qualifier.
2. **Embed**: any screened-in posting whose embedding is missing or whose content changed since it was last embedded.
3. **Semantic score**: cosine similarity against the profile, recomputed for every screened-in posting on every run.
4. **Verdict**: only postings that rank in the top `match.verdict_pool_size` by semantic score (default 200) are worth an LLM call. Each sync judges up to `match.llm_top_k` of them (default 40) that have no current verdict and that you have not called or dismissed yourself, best first, so once the pool is judged a sync with nothing new makes no LLM calls. A failed or stale verdict (profile edited, or posting content changed) is retried on a later sync while the posting ranks in the pool. A posting that later drops out of the pool keeps its verdict.

Editing `profile.json` invalidates screening and verdicts for the whole corpus on the next sync (cheap: only the shortlist gets re-verdicted) but never touches existing embeddings.

## Quickstart

Prerequisites: Go 1.25+, Docker, a [Voyage AI](https://www.voyageai.com/) API key, and an [Anthropic](https://console.anthropic.com/) API key.

```sh
# 1. Secrets and local Postgres
cp .env.example .env               # fill in VOYAGE_API_KEY and ANTHROPIC_API_KEY
docker compose up -d               # starts Postgres + pgvector on localhost:5432

# 2. Your profile
mkdir -p ~/.config/radar
cp profile.example.json ~/.config/radar/profile.json   # then edit it: your real, verified background,
                                                         # including preferences.title_exclusions (see Evaluation pipeline below)

# 3. Config (optional; sane defaults apply without this)
cp config.example.yaml ~/.config/radar/config.yaml

# 4. Build
go build -o radar ./cmd/radar

# 5. Add a company and pull its postings
set -a; source .env; set +a
./radar company add --name "Acme" --ats greenhouse --token acme-board-token
./radar company list                       # note the id printed for Acme, e.g. 1
./radar company confirm <id>
./radar sync

# 6. Review the results
./radar digest --format md --limit 10      # config.example.yaml sets digest.out_path, so this writes to ~/radar-digest.md
cat ~/radar-digest.md                      # or pass --out /dev/stdout to print directly
./radar apply <posting_id>                 # the digest shows each posting's id
```

`sync` fetches, dedupes, embeds new or changed postings, and scores them (semantic similarity plus an LLM verdict) in one pass. `digest` reads what `sync` already scored; it makes no API calls of its own.

`sync` always finishes the work it can, then exits non-zero if any board failed, the evaluation pipeline reported an error, or every requested verdict failed. A few failed verdicts only print a warning, since the next sync retries them.

A failed fetch never closes a board's postings, since the outage may be brief. Postings last seen more than 14 days before the most recent successful fetch are left out of the digest and get no new verdicts. They return if the board starts working again.

Secrets (`DATABASE_URL`, `VOYAGE_API_KEY`, `ANTHROPIC_API_KEY`) come from the environment only, never from `config.yaml`. `~/.config/radar/profile.json` and `~/.config/radar/config.yaml` are personal and are not part of this repo.

## Using RADAR in the browser

```bash
./radar web                                # then open http://127.0.0.1:8080; Ctrl+C stops it
```

The **Jobs** screen lists new jobs that have a verdict, best first, with the description beside the model's reasoning. Each button shows its keyboard shortcut.

- **Your call** (pursue, stretch or skip) is final. It replaces the model's verdict in the list, the filters and the digest, and `sync` stops requesting model verdicts for that job.
- **Dismiss** hides a job from the list and the digest until the company edits the posting.
- **Save** keeps a job to apply to later. **Mark applied** does the same as `radar apply`.

The **Applications** screen lists saved and applied jobs by stage, with any follow-up that is due at the top.

- Change the stage, the follow-up date, the date applied and your notes, or reopen a closed application by giving it another stage.
- **Log a message** records what was said and sets the next follow-up, replacing the old one. Logging with `radar log` clears a follow-up that is due and keeps a later one, unless you set a new one.

The **Contacts** screen keeps the people you talk to. A contact can belong to no company, one or several, and any contact can be attached to a message on any application, which suits agency recruiters. Deleting a contact keeps the messages, without the name.

The server listens on 127.0.0.1 only and refuses requests made by other websites. It has no login, so anyone using your computer account can open it. `--port` changes the port.

## CLI reference

```
radar company add|list|confirm|archive   manage the seed list of companies
radar company update <id>                change a company's job board after it moves (--ats, --token)
radar sync                               fetch, dedupe, then screen/embed/score/verdict the whole corpus
radar digest                             render the ranked digest (--format md|html, --limit, --min-verdict, --out)
radar web                                review jobs, applications and contacts in your browser, on this computer only (--port)
radar excluded                           list recently excluded postings, for the weekly false-negative review (--limit)
radar apply <posting_id>                 mark a posting applied, or update only the flags passed (--resume-variant, --cover-letter, --follow-up DATE|none, --reopen)
radar applications                       list open applications with their ids (--all includes closed)
radar log <application_id>               log a correspondence entry and clear any follow-up that is due (--direction, --channel, --summary, --contact, --follow-up[-date])
radar followups                          list applications due for follow-up today (--stale N also surfaces no-activity applications)
radar close <application_id>             close out an application (--status closed_offer|closed_rejected|withdrawn)
radar contact add|list                   manage contacts (--company, repeatable or left out, --name, --type, --email)
```

Everything else (`discover`, `serve`) is scaffolded but not yet implemented; see Status above. Run `radar <command> --help` for flags.

## Development

Integration tests need Postgres with pgvector and are skipped if `DATABASE_URL` is unset. Run them against a disposable container, not the database that holds your applications:

```sh
docker run --rm -d --name radar-test -p 127.0.0.1:5433:5432 \
  -e POSTGRES_USER=radar -e POSTGRES_PASSWORD=test -e POSTGRES_DB=radar \
  pgvector/pgvector:pg16          # give it a few seconds to start

DATABASE_URL='postgres://radar:test@localhost:5433/radar?sslmode=disable' go test -p 1 ./...
gofmt -l .
go vet ./...

docker stop radar-test            # also deletes its data
```

`-p 1` runs one package at a time, because the packages share the database and some tests count rows across all of it. Tests clean up their own rows, but they assume no other data is present.

Do not reset your main database with `docker compose down -v`: `-v` deletes the volume, including application and correspondence history that `sync` cannot rebuild.

Migrations live in `migrations/*.sql` and are embedded into the binary; `radar` applies any pending migration automatically on startup, so there is no separate migrate step.
