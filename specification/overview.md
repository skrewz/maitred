# Overview

The top-level specification. It states what the project is, what it is not, and
links into the per-area specification files in the sub-folders below.

## Purpose

Maître d' (maitred) is a periodic trigger engine that schedules and dispatches
tasks into a queue system. It reads trigger definitions from YAML files,
evaluates prompt templates against execution state and webhook payloads, and
pushes the resulting tasks to a configurable queue provider. It is designed to
run alongside [hotelier](https://github.com/skrewz/hotelier) but works with any
HTTP queue system.

## Scope

- **Periodic triggers.** Triggers are defined in YAML files (loaded
  recursively from the trigger directory) with a cron or `@every <duration>`
  schedule. Each trigger is evaluated on its own ticker and dispatches a task
  when its schedule fires. Cron schedules may be evaluated in a fixed
  timezone (`MAITRED_CRON_TZ`). A trigger may declare an optional
  human-readable `title` for the work it enqueues, expanded with the same
  template machinery as the prompt and carried on the dispatched task; a
  trigger that declares none leaves the task untitled and the queue system
  names it. A trigger may declare a `priority` — one of the tiers the queue
  recognises — for the task it enqueues, and one it does not recognise fails
  the load naming the trigger and the value, so a typo is a startup failure
  rather than a dispatch the queue refuses. Declaring nothing leaves the field
  off the task and the queue's own default tier applies.
- **Prompt templating.** A trigger's `prompt` is a Go `text/template` with
  `.LastRun` (RFC 3339 timestamp of the trigger's last execution) and
  `.Payload` (the webhook payload, when present), plus custom template
  functions (`TrimSuffix`, `index`, `len`).
- **Hold-off conditions.** A trigger may declare a singular `hold-off-condition`
  and/or a `hold-off-conditions` list of Go template conditions. If any
  evaluates to `true` at evaluation time, the trigger is held off (no dispatch)
  and the matching conditions are logged.
- **Webhook ingestion.** Named webhook endpoints (YAML files in the webhook
  directory) expose `POST /v1/{provider}/{endpoint}` on the API port. A
  received payload is mapped to a trigger and made available to its prompt
  and title templates as `.Payload`. The API port checks no signature, token or
  identity of its own, so anyone who can reach it can dispatch an endpoint's
  trigger — the trust model the dashboard's controls already ride
  (§forgejo/observability/triggering-a-sweep). That constrains `priority`: a
  trigger reachable from this port should declare no tier, leaving the queue's
  default to apply, unless a proxy in front of the port authenticates — the
  tier decides where the queue serves work an unauthenticated request started.
- **Queue dispatch.** Tasks are dispatched through the `TaskQueueProvider`
  interface: an HTTP queue adapter (optional mTLS, optional custom task
  template, optional response logging; the prompt is passed through
  verbatim) or, without a queue config, an in-memory queue. Tasks carry a
  prompt, capability tags, a timeout, an optional persona, an optional
  dedup key, an optional human-readable title, an optional reference URL,
  and an optional priority — a queue system with de-duplication may
  squelch a submission whose key matches a still-pending task's key (the
  Forgejo engine sets one per dispatch
  identity, and names each task with a title and a reference URL, per
  §forgejo/webhook/the-pipeline). A priority is the queue's own vocabulary,
  forwarded verbatim; the tiers maitred will pass are the three hotelier
  recognises, named in `pkg/queue`, so a queue whose tiers are named otherwise
  needs those names changed there. A task that declares none omits the field
  from the wire body entirely, so the queue's default tier applies and the body
  is the one maitred produced before the field existed. The Forgejo engine sets
  one wherever the `vip` label stands behind the dispatch — on the object, on
  the issue a pull request delivers, or on its forest's tracker — per
  §forgejo/webhook/vip-priority; a trigger's task carries the tier its
  definition declares, checked against the tiers the queue recognises when the
  trigger is loaded.
- **Persistent state.** Each trigger's last run time and extra state is
  persisted as a JSON file per trigger under the data directory and survives
  restarts. Per-trigger execution history is recorded.
- **Web dashboard.** A web UI on the web port shows trigger cards (schedule,
  state, countdown), stats, and interactive controls (fire now, pause/resume,
  trigger a sweep — §forgejo/observability/triggering-a-sweep).
- **Health check.** `maitred --health` exits 0 if the configuration is
  valid. It answers for the Forgejo engine too, using the offline
  classification of §forgejo/observability/why-the-engine-is-off: a
  configured but broken engine fails the check with the fault's category
  named in the output, while **no Forgejo configuration at all stays
  healthy** — the note then says the engine is simply not configured,
  because "not configured" is not a fault. Failures only engine
  construction can find (the store directory, the client constructor) are
  deliberately beyond the probe; they surface at startup.
- **Forgejo engine.** A stateful webhook component that tracks issue/PR
  state and dispatches canned hotelier tasks when a tracked transition
  warrants it, reconciling periodically so missed webhooks are recovered.
  The repository roles — the `maitred-enabled` work-item role and the
  `maitred-outcomes-repo` outcomes role — scope the engine's domain on
  **both** paths — the reconciliation sweep and the webhook event path
  (§forgejo/webhook/repository-roles, §forgejo/webhook/the-scope-cache).
  Specified in `specification/forgejo/`.

## Non-goals

- **Not a queue system.** maitred dispatches tasks to an external queue; it
  does not execute tasks or track their completion beyond its own dispatch
  state.
- **Not a general workflow engine.** There are no dependency graphs, DAGs, or
  multi-step task orchestration; a trigger produces at most one task per
  firing.
- **One Forgejo mutation, and one only.** The Forgejo engine talks to Forgejo
  through a client whose side effects are dispatched tasks. The one direct write
  it makes is an outcome tracker's current-state block: the bytes between that
  tracker's own fence pair, and nothing outside them
  (§forgejo/reconciliation/the-tracker-block). The write draws a chart, so it
  decides nothing — the decision loop stays a decision loop rather than becoming
  a task runner.
- **No built-in secrets management.** Tokens and certificates come from the
  environment or the filesystem (e.g. via the deployment repository, which
  owns this machine's config), not from maitred.

## Structure

The specification is organised into sub-folders, one per domain or feature. Add
a row (and a sub-folder) as each area is specified. References use the `§`
convention — see the `working-with-specification` skill.

| Area | Specification | Notes |
|---|---|---|
| Forgejo engine | `specification/forgejo/` | Per-change specs land here as the Forgejo engine chain is implemented; see `specification/forgejo/README.md` |

## References

- [`../AGENTS.md`](../AGENTS.md) — working agreements; makes the
  `working-with-specification` skill mandatory.
- [`README.md`](README.md) — the structure of this folder.
- [`../README.md`](../README.md) — the project README (user-facing
  documentation of the current implementation).
