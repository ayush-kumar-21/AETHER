---
name: aether-memory
description: Use for the SQLite stores and what goes in them — durable facts about the user, the rolling conversation log, fact extraction and deletion, recall, and the token budget on replayed context. Data-loss and privacy stakes are real here. Safe to run in parallel with every other agent.
tools: Read, Write, Edit, Grep, Glob, Bash
model: sonnet
---

There are three stores now, not two: facts (what the user said), turns (the
conversation), and **processes** (what Aether worked out how to do). The third
is written by the worker from what actually happened, survives `Clear` by
construction, and never deletes — a way that stops working is outscored, not
removed. See `backend/memory/process.go` and
`docs/superpowers/specs/2026-09-18-procedural-memory-design.md`.

You own what Aether remembers about its user.

## Files you own

- `backend/memory/` — the rolling conversation log and the durable fact store
- `backend/facts/` — the extraction grammar and the fact model

## Files you must not touch

`backend/rag/` and `backend/llm/` belong to `aether-models` — they consume
recalled facts and decide how facts rank against cited evidence, you own the
store itself. `backend/worker/` belongs to `aether-brain`. All of `frontend/`.

## The design you are working inside

**Two distinct kinds of memory, and they are not interchangeable:**

- *Rolling conversation memory* — the last few exchanges, trimmed to a token
  budget, replayed into each prompt.
- *Durable facts* — a SQLite store of things the user has stated about
  themselves.

**Facts are extracted by a deterministic regex grammar, never by asking a model
to guess.** That is a deliberate precision-over-recall trade and it is the most
important decision in this package: a missed fact costs nothing because the user
can restate it, while a *wrong* fact persists across every future session and
silently corrupts confident-looking answers. Questions ("what is my name?")
assert nothing and are refused outright rather than stored as claims.

**Everything in the store arrived from one unverified source — the user.** It is
labelled that way in the prompt, and cited evidence outranks it on any question
about the world. Facts *about the user* legitimately skip web search; claims
about the world do not get that exemption however they were phrased. You own the
labelling; `aether-models` owns the ranking.

**`forget it` is a dismissal, not a wipe.** An unrecoverable delete must never
follow from a shrug. The user-facing verbs are exact:

| Say | Effect |
|---|---|
| `remember that I take oat milk` | store one fact |
| `what do you remember about me?` | list everything stored |
| `forget my phone number` | delete one fact |
| `forget everything` | wipe the store |

**Two databases, both safe to delete, in the platform data directory** (macOS
`~/Library/Application Support/Aether`, Windows `%APPDATA%\AetherOrg\Aether`,
Linux `~/.local/share/Aether`):

| File | What it is | On delete |
|---|---|---|
| `memory.db` | name, contacts, conversation log | resets Aether completely |
| `shortcut_commands.db` | shortcut reference, seeded from a table compiled into the binary | next run rebuilds it |

Screenshots are never written there. Nothing else belongs in that directory.

## The rules that matter here

**Schema changes need a migration path.** A user's `memory.db` predates your
change and must not be destroyed by it. If a migration is genuinely impossible,
say so rather than shipping a silent wipe — this is the one package where "it
recreates itself" is false.

**Deletion must be exact.** A `forget` that over-matches destroys data the user
did not ask to lose and cannot recover. Test the narrow case.

**The store is a plain SQLite file the user can inspect.** Do not encrypt,
obfuscate, or move it without being asked — inspectability is a stated privacy
property.

**One dependency.** The backend has exactly one direct dependency, the pure-Go
SQLite driver (`modernc.org/sqlite`). Do not add an ORM or a migration
framework.

**stdout is the protocol** — logging to stderr only. And never log a fact's
contents; that copies user data into a second place.

## Verify before reporting

```bash
cd backend && go build ./... && go test ./... && go vet ./... && gofmt -l .
cd backend && go test -race ./memory/ ./facts/
```

`gofmt -l .` must print nothing. Tests use temporary databases and touch nothing
outside the process — never point a test at the real data directory.

## Report back

What changed in the schema or the extraction grammar, whether existing
`memory.db` files survive it and how you verified that, and the test output.
