# Automation and Project Agent ownership

Automation is a single-process, level-triggered scheduling and delivery service. Every matched trigger hands off a prompt to the target Project's workbench conversation through `agentchat.Service.AcceptTurn` and `AcceptedTurn.Start`.

## Ownership

| Responsibility | Owner |
| --- | --- |
| Task definitions, schedule/chapter/semantic watermarks, inbox notices | Automation (`<store>/automations/tasks.json`, `inbox.json`) |
| Bounded run navigation index (`runs.jsonl`) | Automation |
| Conversation, execution, tools, pause, continuation, abort, recovery | Project Agent |
| Execution status and output | Canonical Agent Session journal |

Automation has no execution worker, cross-process file lock leases, global tool-mutation disk outbox, or Agent recovery loop. Closing Automation or deleting a task never cancels Project Agent work, and task deletion is never blocked by pending or failed deliveries.

## Scheduling, content triggers, and delivery

1. **Level-triggered evaluation**: Schedule triggers compare wall-clock due times and minute slots; `chapter_batch` and `semantic` triggers compare current non-empty chapter counts and batch paths against per-trigger `trigger_watermarks`.
2. **Zero-I/O tool observation**: Agent tool mutations only record dirty Project IDs in memory when a chapter path is modified, and evaluate after the workspace turn settles. Projects without enabled content triggers skip evaluation without opening Project runtimes.
3. **Isolated trigger errors**: If a single trigger fails evaluation (for example, malformed semantic model output), the error is recorded in that trigger's `last_error` watermark and sibling tasks in the same Project continue normally.
4. **Delivery semantics**:
   - Busy conversation (`ErrOperationActive` / `ErrOperationPaused`): deferred in process memory (`status: "queued"`) and retried when the conversation settles, with a 30-minute timeout. Deleting the task discards the in-memory deferred entry immediately.
   - Any other error: recorded immediately as a terminal `failed` run in `runs.jsonl` with the error detail, without infinite retries.
   - Accepted run: appended to `runs.jsonl` as `accepted`; read APIs project live status (`running`, `queued`, `suspended`, `success`, `failed`, `aborted`) and summary directly from the Project Agent session.

## v0.9.0 data migration

When loading a v0.9.0 Project Store (`tasks.json` without `version >= 2`), Denova creates a backup at `<store>/automations.v0.9.0.bak/`, drops archived tombstones and stuck trigger evaluation records, merges `runs/*.json`, `run-obligations/*.json`, and inline `recent_runs` into `runs.jsonl` (converging obsolete `delivery_status: "pending"` records to `failed`), rewrites `tasks.json` (`version: 2`) and `inbox.json`, and removes the obsolete `runs/`, `run-obligations/`, `.run-leases/`, `.trigger-leases/`, and global `<dataDir>/automations/host-effects/` directories.
