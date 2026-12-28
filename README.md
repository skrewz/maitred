# Maître d'

> Periodic trigger engine for autonomous task queues.

Maître d' schedules and dispatches tasks into any queue system based on
periodic cron or duration-based triggers. It reads trigger definitions
from YAML files, evaluates prompt templates with execution state, and
pushes resulting tasks to a configurable queue provider.

Designed to run alongside [hotelier](https://github.com/skrewz/hotelier)
but works with any HTTP queue system. See the [Queue Adapter](#queue-adapter)
section for configuration details.

**Warning**: This is alpha grade software. Mostly made to scratch an itch of
mine. Use at your own risk—but let me know if you do.

## Screenshots

![Maître d' Web Dashboard](/docs/screenshot.png)

## Quick Start

```bash
# Build
make build

# Configure triggers
mkdir -p config/triggers.d data
# Edit config/triggers.d/*.yaml with your trigger definitions
# (or organize into subdirectories like config/triggers.d/periodic/, config/triggers.d/webhook/)

# Run
./bin/maitred
```

## Configuration

Triggers are defined as YAML files in `config/triggers.d/` (or any directory
set via `MAITRED_TRIGGER_DIR`). Files are loaded recursively from the
trigger directory and all subdirectories, processed in sorted order by full
path, enabling modular and organized configuration.

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `MAITRED_TRIGGER_DIR` | `config/triggers.d` | Directory containing trigger YAML files (loaded recursively) |
| `MAITRED_DATA_DIR` | `data` | Directory for persistent trigger state |
| `MAITRED_QUEUE_CONFIG` | — | Path to queue adapter YAML config (enables HTTP queue adapter) |
| `MAITRED_WEB_PORT` | `9090` | Port for the web dashboard |
| `MAITRED_API_PORT` | `9091` | Port for the webhook API |
| `MAITRED_WEBHOOK_DIR` | `config/webhook-endpoints.d` | Directory containing webhook endpoint YAML files |
| `MAITRED_CRON_TZ` | *(system local)* | Timezone for cron schedule evaluation (e.g. `Europe/London`, `UTC`, `America/New_York`) |

### Trigger Definition Format

```yaml
triggers:
  - id: "my-trigger"
    type: periodic
    schedule: "0 */6 * * *"
    title: "Nightly research sweep"
    prompt: "Research since {{ .LastRun }}"
    tags:
      - "business-default"
    timeout: 3600
```

| Field | Required | Description |
|-------|----------|-------------|
| `id` | ✅ | Unique trigger identifier |
| `type` | ✅ | Currently only `periodic` is supported |
| `schedule` | ✅ | Cron expression or `@every <duration>` |
| `title` | | Human-readable name for the work the trigger enqueues, sent to the queue system as the task's `title`. A Go template like the prompt, with `.LastRun` available (and `.Payload` on the `@webhook` path); omitted when empty or blank — no default is invented, so the queue system names the task itself |
| `prompt` | ✅ | Go template with `.LastRun` and `.Payload` variables |
| `hold-off-conditions` | | List of Go template conditions, each evaluated one at a time; if any evaluates to `true` the trigger is held off and the matching conditions are logged |
| `tags` | | Agent capability tags for routing |
| `timeout` | | Task timeout in seconds (0 = unlimited) |
| `priority` | | Tier the queue serves the trigger's task at: `firefighter`, `teacher` or `orangutan`. Unset leaves the task at the queue's default tier; an unrecognised tier fails at load, naming the trigger and the value ([§overview/scope](specification/overview.md#scope)) |

### Prompt Template Variables

The `prompt` field uses Go `text/template` syntax. Two template variables are
available:

| Variable | Type | Description |
|----------|------|-------------|
| `.LastRun` | `string` | RFC 3339 timestamp of the trigger's last execution (empty string on first run) |
| `.Payload` | `map` | The webhook payload as a nested map (only available for webhook-triggered runs; absent for periodic runs) |

**Accessing nested payload fields** — use dot notation to traverse the JSON
structure:

```yaml
prompt: "Review PR {{ .Payload.pull_request.title }} by {{ .Payload.sender.login }}"
prompt: "{{ .Payload.repository.name }} received {{ .Payload.commits | len }} commits"
```

**Custom template functions** available in prompt templates:

| Function | Description |
|----------|-------------|
| `TrimSuffix` | Remove a trailing suffix from a string, e.g. `{{ "hello.txt" | TrimSuffix ".txt" }}` → `hello` |
| `index` | Access a map by key, e.g. `{{ index .Payload "some-key" }}` (useful for keys with hyphens or special characters) |

**Examples:**

```yaml
# Periodic trigger — only .LastRun is available
prompt: "Research changes since {{ .LastRun }}"

# Webhook trigger — both .LastRun and .Payload are available
prompt: "Review PR {{ .Payload.pull_request.title }} since {{ .LastRun }}"

# Accessing deeply nested fields
prompt: "{{ .Payload.sender.login }} pushed to {{ .Payload.repository.name }}"

# Using TrimSuffix
prompt: "Process {{ .Payload.repository.full_name | TrimSuffix ".git" }}"

# Using index for keys with special characters
prompt: "Event {{ index .Payload "x-custom-header" }}"
```

### Schedule Formats

**Duration-based** (simple, relative):
```yaml
schedule: "@every 1h"
schedule: "@every 30m"
schedule: "@every 6h"
```

**Cron** (precise, absolute):
```yaml
schedule: "0 */6 * * *"     # Every 6 hours at minute 0
schedule: "@daily"           # Midnight every day
schedule: "@hourly"          # Top of every hour
```

Cron schedules are evaluated in the system's local timezone by default. Set
`MAITRED_CRON_TZ` to override this (e.g. `Europe/London`, `UTC`,
`America/New_York`). This is analogous to the `CRON_TZ` variable in
traditional cron.

### Queue Adapter

Maître d' dispatches tasks to a remote queue system via an HTTP adapter.
Configure it with a YAML config file and point to it via `MAITRED_QUEUE_CONFIG`
or the `--queue-config` flag.

**Example** — `config/queue.yaml`:

```yaml
# Target queue system endpoint
endpoint: "https://hotelier.example.com:8080"

# Optional mTLS client authentication
# Both fields must be set together — omit for no TLS auth
mtls_cert: "/path/to/client.crt"
mtls_key:  "/path/to/client.key"

# Optional: custom task body template (Go text/template syntax)
# Available fields: .ID, .Prompt, .Tags, .Timeout, .Persona, .DedupKey, .Title, .URL, .Priority
# A built-in "json" function marshals values to JSON for safe embedding.
# If omitted, the default template is used (see below).
task_template: |
  {
    "prompt": {{ .Prompt | json }},
    "tags": {{ .Tags | json }},
    "timeout": {{ .Timeout }},
    "persona": {{ .Persona | json }},
    "dedup_key": {{ .DedupKey | json }}{{ if .Title }},
    "title": {{ .Title | json }}{{ end }}{{ if .URL }},
    "url": {{ .URL | json }}{{ end }}{{ if .Priority }},
    "priority": {{ .Priority | json }}{{ end }}
  }

# Optional: log the full response body from the remote system
log_response: false
```

**Default task template** (used when `task_template` is omitted):

```yaml
task_template: |
  {
    "prompt": {{ .Prompt | json }},
    "tags": {{ .Tags | json }},
    "timeout": {{ .Timeout }},
    "persona": {{ .Persona | json }},
    "dedup_key": {{ .DedupKey | json }}{{ if .Title }},
    "title": {{ .Title | json }}{{ end }}{{ if .URL }},
    "url": {{ .URL | json }}{{ end }}{{ if .Priority }},
    "priority": {{ .Priority | json }}{{ end }}
  }
```

The default template omits the `id` field — the remote system is expected
to generate its own. The adapter passes the prompt through verbatim; the
task ID is deliberately not appended to the prompt text (a trailing
suffix would be discarded by prompt-template expansion in the downstream
agent, and could be mis-parsed as a positional argument). For tracing,
the task ID is logged on every dispatch and remains available to custom
templates via `.ID`.

**Task template variables** (available in `task_template`):

| Variable | Type | Description |
|----------|------|-------------|
| `.ID` | `string` | Internal task ID (UUID) |
| `.Prompt` | `string` | Evaluated prompt (passed through verbatim) |
| `.Tags` | `[]string` | Capability tags from the trigger definition |
| `.Timeout` | `int` | Task timeout in seconds (0 = unlimited) |
| `.Persona` | `string` | Persona name (empty unless the dispatch sets one) |
| `.DedupKey` | `string` | Dedup key (empty unless the dispatch sets one); a queue system with de-duplication (hotelier) squelches a submission whose key matches a still-pending task's key |
| `.Title` | `string` | Human-readable task title (empty unless the dispatch sets one); the default template includes `title` only when set |
| `.URL` | `string` | Reference URL for the work, e.g. the triggering issue/PR (empty unless the dispatch sets one); the default template includes `url` only when set |
| `.Priority` | `string` | Queue tier to serve the task at (empty unless the dispatch sets one); forwarded verbatim, so the queue's own vocabulary applies — hotelier accepts `firefighter`, `teacher` or `orangutan` and defaults to the lowest when the field is absent. The default template includes `priority` only when set |

The Forgejo engine sets a dedup key on every dispatch — the dispatch
identity: the issue/PR, the action, the subject for a review fan-out, and the
digest the action declares — so a re-dispatch of the same
`(action, subject, digest)` is squelched by hotelier while the first task is
still pending. On a pull-request row, whose digest the act of dispatching does
not move, that pending-task dedup is what keeps one ready pull request to one
task in flight, the engine's own re-fire bound spacing one unchanged digest to
at most one dispatch per `reconcile_interval` on every path. Each
dispatch also names its work: the title leads with the issue or PR title and
the `repo#number` reference, and ends with the action's verb in a parenthesis
(for example, `Make everything awesome and pink (org/repo#1337) (Review as
lens-a)`) — the queue row carries the dispatched identity as its avatar
already, so the object's name is what leads. The URL points at the pull request
where the dispatch carries one and the issue otherwise. Trigger-based
dispatches leave the key empty, which disables de-duplication, and set no
title or URL.

The `json` template function marshals values to JSON for safe embedding
(e.g. `{{ .Tags | json }}` produces `"["business-default"]"`).

**mTLS authentication** is optional. When both `mtls_cert` and `mtls_key`
are set, the adapter uses TLS client certificate authentication during the
handshake. Only the client certificate is required — system CAs are trusted
for server verification (no separate CA cert needed). When neither is set,
plain HTTP or server-only TLS (if the endpoint uses `https://`) is used.

> **Note**: The queue adapter is a core feature of maître d'. Without a queue
> config, the engine falls back to an in-memory queue that stores tasks in RAM
> only — tasks are never dispatched externally. For production use, always
> configure a queue adapter.

### Webhook Endpoints

Webhook events from external systems (e.g. Forgejo) can trigger existing
triggers by placing YAML files in `config/webhook-endpoints.d/`. Each file
becomes a named provider (filename without extension), and the webhook API
serves them at `/v1/{provider}/{endpoint}`.

**Example** — `config/webhook-endpoints.d/forgejo.yaml`:

```yaml
endpoints:
  - name: "pull_request"
    trigger_id: "pr-review"
    response: '{"status": "submitted"}'
```

This exposes the endpoint `POST /v1/forgejo/pull_request`. When Forgejo
sends a webhook, the raw JSON payload is available in the trigger's prompt
template as `.Payload`:

```yaml
triggers:
  - id: "pr-review"
    type: periodic
    schedule: "@every 1h"
    prompt: "Review PR {{ .Payload.pull_request.title }} since {{ .LastRun }}"
```

Provider names must consist only of `[a-z0-9-]` characters. The `.Payload`
template variable works with nested JSON — you can access deeply nested fields
via dot notation (e.g. `{{ .Payload.sender.login }}`).

The webhook API runs on a separate port from the web dashboard (default `9091`,
configurable via `MAITRED_API_PORT`). TLS termination is expected to be handled
by a reverse proxy in front of the API port. A trigger's `priority` is served
exactly as declared, so read the port's trust model in
[§overview/scope](specification/overview.md#scope) before declaring a tier on a
trigger reachable from it.

## Web Dashboard

Besides the trigger cards (fire now, pause/resume), the dashboard shows the
Forgejo engine's sweep operations — today the reconciliation sweep — when the
engine is up, and the issues and pull requests it tracks. The tracked view is
laid out by-repo: one anchored heading per repository, an issues tab and a
pull-requests tab under each, and click-to-open watermark and reason cells
whose embedded newlines are respected (see
`specification/forgejo/observability.md`). The dashboard re-reads this view on
a timer and rebuilds it only when what it read has changed, so your tab
choice, opened cells and cursor position survive a refresh. A poll it cannot
read forgets nothing but renders the section empty until a read succeeds again
— the rows come back with their state intact. Each sweep gets a **Trigger**
button that opens a confirmation modal; confirming starts the sweep
immediately instead of waiting for the next
reconcile tick. A sweep is the backstop for webhook deliveries the engine
missed, so the modal asks whether you have taken the steps that make the button
unnecessary before anything runs. The same can be driven over the API:
`GET /api/forgejo` lists the sweep catalog in its `sweeps` field,
`POST /api/forgejo/sweeps/{id}` starts one (a sweep already in flight is
skipped, as with a scheduled sweep), and `GET /api/forgejo/outcomes`
lists the current forests — each `ideation` root in the outcomes
repositories paired with the `outcome` tracker it blocks — alongside
the **past forests** in a `past_forests` field: a forest is current
while its root or its tracker is open, and past once both have closed,
enumerated from one stateless listing of each outcomes repository, which
the walk reads one issue number at a time so one forest is counted once
even when the forge's paging hands a row twice,
each forest carrying the picture the engine drew from that forest's graph on the
last sweep tick, and
the **warnings** saying whether the forest is waiting on a person: an
approved, mergeable pull request that the merge gate would fire at and
holds nothing else off, which has sat unmerged past a threshold
(`stale_merge_threshold`, one hour by default), or a `human-task` whose
work-order blockers have all closed. A warning is a reference — repository,
number, title and URL — and those may live in repositories the view did
not previously name. Like the tracked view, the outcomes view answers
from memory: the forest set is
rebuilt on the reconcile sweep's tick rather than per request, so
polling it is a freshness choice rather than a cost one, and its
enumeration cost and audience are spelled out where the view is
specified (see `specification/forgejo/observability.md`). The dashboard
also serves that view as a page at `/outcomes` (reachable from the
header), where a pair of tabs — **Current forests** and **Past
forests**, each carrying its count — chooses the list: one tall row per
forest, opening with a heading naming the forest — its tracker's or
root's title, stripped of its leading 🧐 or 📋 and of the repository
references its own links already carry — linking out to its ideation
root and its tracker with their states, drawing each forest's picture —
the Mermaid source the payload carries — underneath those links with the
region's recency stamp beneath it, where a click of the drawing opens it
full screen (Escape or a click outside closes it) and a source that will
not parse falls back to the source as text. The Mermaid runtime that
draws it is vendored into the page's own assets and served by the server,
so the page needs no network beyond the server itself to render. Each
forest the payload says is waiting on a person is marked with one ⚠️
entry per warning linking to the issue or pull request holding it up,
while a past row states its warnings as not walked rather than
implying that a finished forest waits on no one, and the page states
plainly when the engine is off or there are no
forests instead of rendering an empty rectangle.

The same walk's record serves one more view: `GET /api/forgejo/held-back`
flattens the warnings of every current forest into two lists — the
`human_task_blocking` waits, and the `stale_agentic_merge` deliveries the
merge gate would fire at standing unmerged past `stale_merge_threshold` —
where a row is the reference, the labels the object carries, the age
of the wait and the forest it holds back. Like the outcomes view it
answers from the last sweep tick's snapshot, so polling it is a
freshness choice and not a cost one. The dashboard serves it as a page
at `/held-back`, linked from the header on every view, listing the two
halves under **Held back by a human** and
**Ready for automatic action**. A row is headed by the forest its wait
holds back — the tracker's or root's title, stripped of its leading
🧐 or 📋, sharing the outcomes page's doodle-strip, the forest's
repository standing in where the title gives no name — and links
the waited-on object by its title first, its `owner/repo#number`
address trailing, so the row says what is waiting rather than where it
lives. It states how long the wait has stood, and links to the object
rather than quoting it: the
page carries no issue or pull-request body, so the prose stays in the
forge, behind its authentication.

The same tick lands each current forest's drawing on its own tracker: the engine
renders the forest into Mermaid and rewrites only the region of that tracker's
description held between the `<!-- maitred:forest:begin -->` and
`<!-- maitred:forest:end -->` markers, under a
`Last revisited by maître d' engine:` stamp rendered in `tracker_timezone` —
the attribution says the engine, not an agent, drew the picture. That region
is the one thing the engine writes to Forgejo; an issue's title, state and
labels, and every other issue's body — a
member's, or a grouping issue's whose body drives a landing decision — stay as
they were found. The engine draws that region the same way as part of handling
any event that touches the forest — an event on an object of it (a root, a
tracker or a member), or a cascade that dispatches its wrap-up — so the
tracker's block and the `/outcomes` picture move within the event rather than
waiting for the next sweep, and a draw that changes nothing writes nothing at
all; a draw that fails is logged and holds nothing up. See
`specification/forgejo/reconciliation.md` and
`specification/forgejo/config.md`.

The dashboard has no authentication of its own: like the trigger cards'
fire-now and pause/resume controls, the sweep trigger is reachable by anyone
who can reach the web port, which binds every interface — and a sweep fired
from there now writes to the forge with the engine's own token, since landing
the current-state block is the tick's last step, not only its queueing of
decisions. It is therefore
meant to sit on a trusted network or behind a reverse proxy that authenticates
before forwarding — the port must not be reachable from networks the operator
does not trust, including indirectly: a script on any web page open in a
machine that can reach the port can POST to it without a CORS preflight. If
the dashboard must outgrow that trust model, identity enforcement belongs in
one middleware over every mutating endpoint, not in one endpoint here.

## Architecture

```
┌─────────────────────────────────────────────────┐
│                    Maître d'                    │
│                                                 │
│  config/triggers.d/   pkg/engine/   pkg/state/  │
│  ┌──────────────┐    ┌──────────┐   ┌────────┐  │
│  │ YAML files   │───►│ Engine   │──►│ JSON   │  │
│  │ (parsed at   │    │ (cron    │   │ files  │  │
│  │  startup)    │    │  ticker  │   │ per    │  │
│  └──────────────┘    │  goroutine│  │ trigger│  │
│                      └────┬─────┘   └────────┘  │
│                           │                     │
│                           ▼                     │
│                    ┌──────────────┐             │
│                    │ TaskQueue    │             │
│                    │ Provider     │             │
│                    └──────┬───────┘             │
└───────────────────────────┬─────────────────────┘
                            │
                            ▼
                  ┌──────────────────┐
                  │  Queue System    │
                  │ (hotelier, etc.) │
                  └──────────────────┘

  ┌─────────────────────────────────────────────────┐
  │              Webhook API (port 9091)            │
  │                                                 │
  │  config/webhook-endpoints.d/  pkg/webhook/      │
  │  ┌──────────────┐    ┌────────────┐             │
  │  │ YAML files   │───►│ Handler    │──► Engine   │
  │  │ (parsed at   │    │ /v1/{      │   (reuses   │
  │  │  startup)    │    │  provider} │   prompt    │
  │  └──────────────┘    │  /         │   engine)   │
  │                      │  endpoint  │             │
  │                      └────────────┘             │
  └─────────────────────────────────────────────────┘
```

```
┌─────────────────────────────────────────────────┐
│                    Maître d'                    │
│                                                 │
│  config/triggers.d/   pkg/engine/   pkg/state/  │
│  ┌──────────────┐    ┌──────────┐   ┌────────┐  │
│  │ YAML files   │───►│ Engine   │──►│ JSON   │  │
│  │ (parsed at   │    │ (cron    │   │ files  │  │
│  │  startup)    │    │  ticker  │   │ per    │  │
│  └──────────────┘    │  goroutine│  │ trigger│  │
│                      └────┬─────┘   └────────┘  │
│                           │                     │
│                           ▼                     │
│                    ┌──────────────┐             │
│                    │ TaskQueue    │             │
│                    │ Provider     │             │
│                    └──────┬───────┘             │
└───────────────────────────┬─────────────────────┘
                            │
                            ▼
                  ┌──────────────────┐
                  │  Queue System    │
                  │ (hotelier, etc.) │
                  └──────────────────┘
```

## CLI Flags

| Flag | Description |
|------|-------------|
| `--trigger-dir` | Directory containing trigger YAML files (overrides `MAITRED_TRIGGER_DIR`) |
| `--data-dir` | Directory for persistent trigger state (overrides `MAITRED_DATA_DIR`) |
| `--queue-config` | Path to queue adapter YAML config (overrides `MAITRED_QUEUE_CONFIG`) |
| `--web-port` | Port for the web dashboard (overrides `MAITRED_WEB_PORT`) |
| `--api-port` | Port for the webhook API (overrides `MAITRED_API_PORT`) |
| `--webhook-dir` | Directory containing webhook endpoint YAML files (overrides `MAITRED_WEBHOOK_DIR`) |
| `--version` | Print version and exit |
| `--health` | Health check mode (exits 0 if the configuration is valid; a configured but broken Forgejo engine is unhealthy and names its category, no Forgejo config at all is healthy) |

## Development

```bash
make test           # Run all tests (lint + coverage + race)
make lint           # go vet + gofumpt check
make test-coverage  # Tests with coverage report
make test-race      # Tests with race detector
make build          # Build binary
make clean          # Remove build artifacts
```

See [AGENTS.md](AGENTS.md) for project conventions.

How a change lands: a pull request lands only when all three review lenses
hold an undismissed approval at the same head, as specified in
[§forgejo/decisions/review-lenses](specification/forgejo/decisions.md#review-lenses).
That is necessary but not sufficient: the merge gate also refuses a connected
issue with an open blocker, and an approved pull request whose work carries no
`agentic-auto-merge` opt-in — on the pull request or on the issue it delivers —
waits on a human
([§forgejo/decisions/merge-gate](specification/forgejo/decisions.md#merge-gate)).
As a second line of defence behind the engine's gate, the forge requires three
approving reviews on `main` through branch protection.

## License

MIT
