# fulcrum

The subscriber CLI for [Fulcrum](https://usefulcrum.ai): sync your
organization's codified estimation knowledge to your machine, see what
drifted, and publish your edits back as reviewable proposals. Bare
`fulcrum` opens an interactive terminal UI; every subcommand stays
scriptable for CI and agent harnesses.

**Status: pre-release.** The API kernel and state engine are done and
golden-tested against the server's vendored contract corpus; the CLI verbs
and TUI are landing next. `v0.1.0` is the first tagged release — the version
is 0.x because the surface is still moving, not because it is untested.

## Quickstart

1. Sign in to your Fulcrum server and mint a personal API token at
   **Settings → Developer** (`/settings/developer`). It is shown exactly once.
2. Install.

   macOS, via the tap:

   ```sh
   brew install headwayio/fulcrum/fulcrum
   ```

   Linux, or macOS without Homebrew — Homebrew casks do not work on Linux at
   all, so this is the path there rather than a second-class alternative:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/headwayio/fulcrum-cli/main/install.sh | sh
   ```

   It picks the right build for your OS and architecture, verifies the
   download against the release checksums, and installs to `/usr/local/bin`
   or `~/.local/bin` — whichever it can write. Set `FULCRUM_BIN_DIR` to choose,
   or `FULCRUM_VERSION` to pin a tag.

   With a Go toolchain already to hand, `go install
   github.com/headwayio/fulcrum-cli/cmd/fulcrum@latest` also works, though it
   reports its version as `dev`.

3. Connect and sync:

   ```sh
   fulcrum login    # server URL + token, validated live, stored in your OS keychain
   fulcrum sync     # documents land in ~/.fulcrum/skills
   ```

When a document moved on both sides, `fulcrum merge` (or `m` in the TUI)
three-way merges the server's version into yours against the copy from your
last sync — clean where the changes do not overlap, git-style conflict
markers where they do. If your side is not worth keeping, `fulcrum revert`
(or `x`) takes the server's version instead and files your copy under
`.fulcrum/discarded/`.

Trying something out? `fulcrum skills beta <slug>` (or `b` in the TUI) makes
your version `<name>.beta.md` and lets the canonical one keep syncing beside
it. Your beta is what installs into projects — under the canonical name, so
agents still see one skill by that name — `fulcrum merge` pulls the team's
newer version into yours, publishing proposes yours as the team's next, and
`--drop` hands authority back.

`fulcrum skills install <project-dir>` writes the org's skills into every
harness format a project might read, because one project often drives
several agents:

| format   | path                              | read by                                  |
| -------- | --------------------------------- | ---------------------------------------- |
| `claude` | `.claude/skills/<slug>/SKILL.md`  | Claude Code                              |
| `shared` | `.skills/<slug>/SKILL.md`         | Kimi Code, OpenCode, other SKILL.md agents |
| `agents` | managed block in `AGENTS.md`      | Codex, Kimi Code, the AGENTS.md convention |

The project is remembered, so every later `fulcrum sync` refreshes all of
them — no harness is left reading yesterday's skills. Only fulcrum's own
block in `AGENTS.md` is touched; the rest of that file is yours. Narrow it
with `--target claude|shared|agents|auto` if you want less.

If your token reaches more than one organization, Fulcrum asks which one —
the TUI shows a picker and remembers the answer; scripted setups set
`FULCRUM_ORG_ID`.

Then run `fulcrum` with no arguments for the interactive view, or script it:
`fulcrum status --json` exits 0 when everything is fresh, 1 when anything is
behind/drifted/conflicted, 2 on network/auth/config errors.

Scripted setups skip `login` entirely — the Ruby reference client's exact
four env vars work here too: `FULCRUM_URL`, `FULCRUM_API_TOKEN`,
`FULCRUM_ORG_ID`, `FULCRUM_SKILLS_DIR`.

## Project context documents

A project's **Context** tab holds the markdown its people and agents work
from. Every document there has one source: written in Fulcrum, or mirrored
read-only from a repository. Nothing syncs both ways.

**Mirror a repository's files** from CI on every merge to main. List them in
`.fulcrum-docs.json` at the repository root and commit it. It cannot live in
`.fulcrum/`, which `fulcrum context` keeps out of version control:

```json
{
  "project": 44,
  "documents": [
    "CLAUDE.md",
    {"path": "AGENTS.md", "title": "Agent rules"},
    "docs/decisions/**/*.md"
  ]
}
```

```sh
fulcrum docs push --yes   # GITHUB_REPOSITORY and GITHUB_SHA name the source
```

A push replaces the mirrored set, so a file no longer listed is archived in
Fulcrum; the push names what it is about to archive first. A listed file that
is missing, a glob that matches nothing, or a file over 512 KB stops the push
before anything is sent. `--dry-run` shows what would go, without asking the
server.

The mirrored set belongs to the project, not to the repository. If another
repository already mirrors into the same project, a push would archive or
overwrite its documents, so the push stops and names them.
`--replace-other-repositories` goes ahead anyway.

Only the repository's own files are read:

- A glob matches the files git tracks, so an ignored or untracked file in the
  checkout is not sent. `**` as a whole path segment spans directories; `*`,
  `?` and `[…]` stay within one. In a git repository a glob needs `git` on
  `PATH`: without it the push stops. Files listed by name need no git.
- A wildcard never matches a name that begins with a dot, so `config/*` does
  not pick up `config/.env`. Spell the dot out to mirror a hidden file:
  `.github/*.md`.
- A symbolic link is followed only when it is listed by its exact path and
  leads to a file inside the repository (`AGENTS.md` pointing at `CLAUDE.md`
  works). One that leaves the repository stops the push.
- Nothing under `.git`, `.fulcrum`, `node_modules` or `vendor` is sent, by a
  glob or by name, however the directory's name is capitalised (`.GIT` is
  `.git` on a Mac's file system).

**Read them locally.** `fulcrum context` (or `fulcrum docs pull`) writes the
documents written in Fulcrum, and the generated project digest, to
`.fulcrum/context/<slug>.md`. Mirrored documents are skipped, because their
source is the repository. A file you edited is never written over; one you
did not edit is removed once its document is archived in Fulcrum. Both
commands add `.fulcrum/` to `.gitignore` first, and write no document when
they cannot: the documents are yours, and the repository may be your client's.

**Propose an edit** with `fulcrum docs propose .fulcrum/context/<slug>.md
--note "why"`. It sends the body with the digest it was pulled at, so the
reviewer can see whether it was made against the current version. Nothing
changes until a person applies it on the Context tab. A markdown file you
wrote there yourself proposes a new document.

The MCP bridge tells the agents it serves to use the same knowledge. They
check accepted project notes and context documents before making a call, and
propose a note when a rule is stated, a choice is made, or a non-obvious
failure is explained. Facts about one person's machine stay in that agent's
own memory. They are told to keep secrets, credentials and personal data out
of a note or a document proposal, because anyone on the project can read a
proposal before it is accepted.

## Agent time and tokens

`fulcrum mcp install` registers the MCP bridge and a hook that records an
agent's work on the card it is working. When a session calls `start_work`
through the bridge, the bridge pins the session to that card and to the
episode the call opened; the hook then reads the session's transcript each
time the agent hands back and posts its new turns to that episode, even when
they arrive after `finish_work`.

A turn runs from the input that woke the agent to its last response before
it handed back. In OMP that input can be a prompt, an IRC message or a
background job's result: a message that wakes an idle subagent starts a new
turn, while one that arrives mid-run, with tools still pending, is part of
the current one.

To see what a session would record without posting anything:

```sh
fulcrum hook stop --dry-run --session <session id> --transcript <file.jsonl> --cwd <checkout>
```

It prints the card, the pin's window and episode, each turn it would post,
and their active time and tokens.

## Recording decisions

A change an agent makes to a project's plan through Fulcrum — a phase's
dates, an estimate, a release — is data that every other agent and
Fulcrum's in-app chat can read. Why it was made is not: it lives only in the
conversation that made it. So the bridge's instructions ask the agent to
record each decision its person makes as a `decision` note at the time, with
the reason and the person's own words, and the server repeats that after a
call that changed the plan.

The Stop hook that `fulcrum mcp install` registers for Claude Code is the
backstop. When the session's transcript shows a Fulcrum call that changed a
plan, its cards or their estimates, and no `propose_project_note` or
`revise_note_proposal` after it, the hook keeps the agent going for one more
step and asks it to record the decision behind the change, or to say none
was made. Previews and settings reads do not count. When a matching tool
result is available, errors and “Nothing to change” replies do not count
either. A failed note cannot clear an earlier change. It asks once about the same calls, never for a subagent, and never
again on the step it asked for; if it cannot save that it asked, it does not
ask. An existing install gets this with the new binary; nothing is
reinstalled. To turn it off, set `FULCRUM_DECISION_PROMPT=off` in the
environment the harness runs hooks in.

OMP has no such backstop: its hook runs after the agent has stopped and
cannot give it another step. OMP sessions get the instructions and the
server's reminder only.

## Design commitments

- **Nothing leaves your machine without an explicit confirmation.** Publishing
  is per-document and opt-in; `push-facts` shows the full payload first.
- **The sync workspace is shared.** `.fulcrum-sync.json` is byte-compatible
  with the Ruby reference client (`bin/fulcrum-skills` in the server repo);
  either client can read the other's state.
- **The contract is pinned.** `corpus/` vendors the server's golden fixtures;
  CI replays them byte-exact, so cross-repo drift fails a build instead of a
  user.

## Development

```sh
go test ./...
go vet ./...
```

## License

Apache-2.0. See [LICENSE](LICENSE).

Permissive on purpose: this is the client, and it is worth nothing without a
Fulcrum server to talk to, so restricting it would buy no protection and cost
every enterprise legal review that looks at what a developer installed.
