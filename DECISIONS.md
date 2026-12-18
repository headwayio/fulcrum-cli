# Decisions

## 2026-07-29 — Bubble Tea line: v2 (charm.land)

Pinned at TUI kickoff, per plan: v1.3.x unless v2 is GA that week — and the
entire v2 line is GA (bubbletea v2.0.8, bubbles v2.1.1, lipgloss v2.0.5,
glamour v2.0.1, teatest/v2 tracks charm.land/bubbletea/v2). We take v2
everywhere under the `charm.land` module paths. **Never straddle**: no v1
charm dependency may enter the graph, and any future major bump migrates the
whole set in one change.

## 2026-07-29 — Experimenting is a beta beside the canonical, not a conflict

A developer trying something out used to have one option: leave the document
dirty. Sync then skipped it, so the team's updates never landed, the merge
base rotted, and the row sat in `CONFLICTED` — a state that means *resolve me
now*, which an experiment is not.

A local variant splits the two roles the file was serving. The canonical
document keeps syncing, always clean, always current. `<name>.beta.md` is the
developer's, and it is what installs into projects — **under the canonical
name**, so a harness still sees exactly one skill by that name. Two skills
with overlapping purpose in one context window is how you get an agent that
follows neither, which is why a renamed side-by-side variant is deliberately
*not* what this does; `fulcrum skills new` covers that case.

The variant carries its own merge base (the canonical it forked from), so
`fulcrum merge` pulls the team's newer version into it and publishing sends a
truthful `base_digest` however far the canonical has moved. `status` exits 1
only when the canonical has moved past the variant — running your own version
is a choice, not staleness; the team moving is the thing worth acting on.

## 2026-07-29 — The workspace is not a git repo

Sync state is three content snapshots plus SHA-256 digests: the pristine copy
from the last sync (`.fulcrum/base/`), the working file, and the server's
digest recorded at that sync. Classification compares hashes; diffs and
merges run over the snapshots. That is the same *shape* as a git merge base,
without a git object database.

We keep it that way. The workspace is shared with the feature-frozen Ruby
client, which knows nothing about git; the server is already the versioned
store (skill versions carry their own provenance); and making the directory a
repo would mean inventing synthetic branches for "what the server has" —
mapping fulcrum's model onto git's rather than the reverse. What git actually
buys — a real three-way merge — we implement directly in `internal/diffx`,
verified to produce byte-identical output to `git merge-file` on the same
inputs.

External merge tools stay reachable through the standard interchange format:
a conflicted merge writes git-style conflict markers, and `e` hands the file
to `$EDITOR`, so lazygit, nvim's diff mode, or anything else works without
fulcrum knowing about them. If a workspace git history is ever wanted for
browsing, that is an additive follow-up (init a repo, commit on sync) and does
not change the model above.

## 2026-07-29 — TUI v1 diff descope

Diffs render as unified *text* diffs (go-udiff, lipgloss-colored) for JSON
and markdown alike. The structural JSON-path diff and the three-way
conflicted panel are v1.1: risk H1 in the plan pre-commits this descope so
the diff screen cannot hold the v0.1.0 tag.

## 2026-10-09 — OMP telemetry reads the transcript directly; the hook lives at user scope

`fulcrum hook stop` now parses OMP session files as well as Claude Code's,
detected per record rather than by a flag: OMP writes `type: "message"` with
the speaker in `message.role` (`user` / `assistant` / `toolResult`) and usage
as `{input, output, cacheRead, cacheWrite}`, one record per model response
keyed by the record id. The turn arithmetic — count a response once, never
let tool output end a turn — is unchanged, so both harnesses produce the
same numbers for the same work. We did not add an OMP-specific payload: the
OMP hook factory builds the Claude-shaped Stop payload itself from
`ctx.sessionManager.getSessionFile()` / `getSessionId()`, so the command has
one input contract.

The factory is written to `~/.omp/agent/hooks/post/fulcrum-telemetry.ts`,
not the project's `.omp/hooks/`. Same reasoning as the Claude hook staying
out of the committed settings file: it names this machine's binary by
absolute path, and a hook is a side effect a teammate did not ask for. OMP
loads user hooks in every project, which is harmless — with no pin the
command records nothing. The MCP server entry for OMP is the existing
`.mcp.json`, which OMP reads as its portable fallback; writing
`.omp/mcp.json` too would register the server twice.

Two events because OMP fires them differently per session kind:
`session_stop` for the main session (awaited before settle, so the
transcript is complete; never fires for subagents) and `agent_end` for
subagent sessions, whose transcripts sit inside the parent's session
directory under the agent's name. A subagent's whole assignment is one turn,
which is what it is: one prompt, one hand-back.

## 2026-10-09 — Telemetry follows the session, with the checkout pin as fallback

The checkout pin is one card per checkout: right for a developer at a
keyboard, wrong the moment a session fans work out to subagents that each
pick up a card, because they all share the checkout. So `start_work` now
pins the SESSION: when it passes through the MCP bridge carrying a
`session_ref`, the bridge fetches the card's brief (as `fulcrum work` does)
and writes `<config dir>/session-pins/<ref>.json` with the numeric ids and
role; `fulcrum hook stop` reads that pin for the transcript's session id
before falling back to the checkout's. One file per session because several
bridges and hooks run at once; written whole and renamed so a hook never
reads a torn pin.

The model does not know its own session id, and should not have to. The OMP
hook factory fills `session_ref` into `start_work` / `finish_work` calls
from `ctx.sessionManager.getSessionId()` when the model left it blank, and
keeps one the model named. The pin is never cleared by `finish_work` — the
turn that called it is still being written when the hook fires — and is
replaced by the session's next `start_work`. (Superseded 2026-10-14:
`finish_work` now closes the pin's window — see "A session pin is a window".)

Claude Code gets the same two halves through its own hooks. `SubagentStop`
carries the parent's session_id plus the subagent's agent_id and
agent_transcript_path — verified against real payloads on 2026-10-09 — so
`hook stop` reads the subagent's file and records it under
"<session_id>/<agent_id>", the ref `SessionRef` builds; a subagent's
PreToolUse payload carries the same agent_id, so `hook tool-use` names the
call identically and the pin and the transcript meet. The PreToolUse
answer uses Claude Code's `updatedInput` contract with `permissionDecision:
"allow"`, which is honest for the two tools it is narrowed to: they only
open and close a work episode. Codex and Kimi remain declined for
telemetry; nothing here changes what they record, which is nothing.

## 2026-10-14 — A session pin is a window

A session pin used to claim every turn of its session above the watermark,
for as long as it existed. That is right for a subagent whose whole life is
one card, and wrong for a session that works several: an orchestrator
running QA across many cards opens an episode on one of them mid-session,
and the next Stop hook would have posted its entire history to that card —
observed on a real session, 25 turns, 1h35m and about 47M tokens about to
land on one card for work that was mostly about others — and then kept
posting every later turn there until the session's next `start_work`.

So the pin now carries a window. The MCP bridge records `started_at` when
`start_work` passes through with a `session_ref` (the moment the call
arrived), and `finished_at` when the same session's `finish_work` names the
card the pin is for — by the card's short id, which the bridge takes from
the brief it already fetches, in any case, or by its numeric id, so a
session that starts with "1994" and finishes with "FUL-17" still closes its
window. A `finish_work` for any other card leaves the pin
alone; a later `start_work` replaces the pin with a fresh, open window.
`fulcrum hook stop` posts only turns that overlap the window — `ended_at >=
started_at` and, once closed, `started_at <= finished_at` — so the turn
that called `start_work` counts (it ends after the pin is written) and so
does the turn that called `finish_work` (it started before the window
closed). This replaces the 2026-10-09 line "The pin is never cleared by
`finish_work`": the pin is still not deleted, for the reason given there,
but `finished_at` stops it claiming anything after the finishing turn.
Windows work per prompt, because a turn is one prompt to settle: start A →
finish A → start B inside one prompt puts that turn on B and nothing on A,
so give each card its own prompt.

Turns the window excludes still advance the session's watermark, so they
are never reconsidered and never land on a later pin. The watermark only
ever moves to just below the next turn still to post, so excluded turns
between posted ones are settled with them and a failed post re-sends
exactly what it failed to send. The cost is deliberate: a turn whose post
failed and was not retried before the next `start_work` is lost rather than
put on the wrong card.

A pin with no `started_at` — written by a bridge from before this change —
and the checkout pin from `fulcrum work` have no window and post every turn
above the watermark, as before. `--dry-run` prints the window and how many
turns it would post and pass over. The OMP hook factory is unchanged: it
already fills `session_ref` into `finish_work` as well as `start_work`.

## 2026-11-06 — A message that wakes an idle agent starts a turn

The transcript parser started a turn only on a user record. OMP wakes an
idle agent with a `custom_message` instead (an IRC message, a background
job's result), so a subagent woken again after handing back had its
whole new round folded into the turn before it. That turn's index was
already posted when the agent first handed back, and the server ignores a
turn index it already holds, so every such round recorded nothing. On real
sessions this was every follow-up round: a fix round started by IRC, the
second episode on the same card, the answer to a QA report.

A `custom_message` now starts a new turn when it arrives after the agent
handed back: its last response ended for a reason other than `toolUse`
(OMP's `stopReason`; Claude Code's `stop_reason` reads the same way), or
OMP recorded `session_exit` since. One that arrives mid-run, while tools
are pending, is steering and stays in the current turn. A user record
starts a turn wherever it falls, as before. `session_exit` also closes the
turn: OMP resolves a tool call left pending at exit as an aborted, empty
response only when the agent is woken again, and that record must not
stretch the old turn across the idle time.

OMP stamps an injected message when it was sent, which can be before an
earlier round ended (an IRC message sent while the agent slept, delivered
after the round a job result started). Turn starts therefore use the
latest timestamp seen so far, so a turn never starts inside the one before
it.

Turn indices stay stable: the transcript is append-only and each record's
meaning depends only on what came before it. They do change once, for a
transcript parsed before and after this change, because rounds folded into
an earlier turn become turns of their own and push later indices up. A
session that is running across the upgrade, has a woken round followed by
a typed prompt, and posts through a pin without a window can post that
prompt's turn a second time under its new index. Windowed pins post only
turns inside the window, which limits this to turns inside the open window.

## 2026-11-06 — A session's turns name the episode its start_work opened

The hook never said which episode a turn belonged to, so the server put it
on the card's open episode, else its latest. A subagent's turns post when
it hands back, after its own `finish_work`, and by then a QA pass or a fix
round may have opened another episode on the same card: the turns landed
on that one. The same happens to a turn whose post failed and was retried
later.

The MCP bridge already reads `start_work`'s reply ("Started episode 3 on
FUL-17 as Development. …") for the role; it now also stores the episode
number in the session pin, and `fulcrum hook stop` sends it as `episode`
on every turn it posts from that pin. The telemetry endpoint takes
`episode` per turn and records it as given, open or closed. `finish_work`
keeps it in the pin with the window, so the finishing turn and anything
else the window claims still go to that episode; the session's next
`start_work` replaces the pin, episode and all.

A pin from an older bridge, a reply without a number and the checkout pin
from `fulcrum work` name no episode; their turns omit the field and the
server chooses as before. `--dry-run` prints the episode beside the window,
and lists each turn it would post.

## 2026-12-18 — The Stop hook asks once for the decision behind a plan change

Decisions made with an agent outside the app never reached Fulcrum unless the
agent happened to write a note, so the in-app chat contradicted them. The
server now asks for decision notes in its instructions and after each change
(crows-nest `Mcp::DecisionCapture`), but both rely on the model. The Stop hook
adds the one part that does not: it reads the transcript, and when a Fulcrum
call that changed a plan has no note after it, it answers Claude Code with
`{"decision":"block","reason":…}`, which gives the agent one more step with
the reason as its instruction.

It reuses the existing Stop hook rather than adding an event, so installs
already in place get it with the binary. It runs before telemetry and needs
no pin: most plan work is not on a card. How many plan calls it has asked
about is kept per session in the telemetry state (`decisions_asked_through`),
so the same calls never ask twice, and the agent can answer "no decision" and
be left alone. It never blocks a subagent's stop or a Stop that a hook already
continued (`stop_hook_active`), and it fails open: a transcript it cannot
read, or state it cannot save, means no block, because a block it cannot
remember would repeat every turn.

The plan tools are listed here as well as on the server. A tool missing from
this list costs a missed reminder, never a wrong one, so the duplication is
accepted rather than fetched at hook time, which would put a network call in
every Stop.

PreCompact was considered and left out: Claude Code does not let a PreCompact
hook give the agent a step, and the Stop that ends the turn that made the
change comes first anyway. OMP's hook runs after the agent has stopped and
cannot continue it, so OMP gets the instructions and the server's reminder
only.

