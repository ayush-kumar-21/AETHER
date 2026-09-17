# Self-map HUD: Aether's architecture, explorable, from a shipped asset

**Date:** 2026-09-18
**Status:** designed

A full-screen heads-up display showing Aether's own architecture: what its
subsystems are, what they do in their own words, and which ones reach which.
Opened from the skills grid, closed with Escape.

The point is self-knowledge rather than decoration. The prose a node shows is
the package's own doc comment, and the connections are real call and import
counts — so the map cannot claim a relationship the code does not have, and
cannot describe a package in words nobody wrote.

## Where this sits

```mermaid
flowchart LR
    subgraph Dev["Development only"]
        Graphify["graphify-out/graph.json<br/>3,048 nodes · 3.2MB · gitignored"]
        Distil["backend/cmd/selfmap<br/>./run.sh selfmap"]
    end
    subgraph Repo["Committed"]
        Asset["frontend/assets/selfmap.json<br/>24 nodes · 46 edges · ~30KB"]
    end
    subgraph App["Flutter app"]
        HUD["self_map.dart<br/>CustomPainter"]
        Shell["app_shell.dart<br/>existing morph spring"]
    end
    subgraph Swift["macOS shell"]
        Frame["bigFrame(): panel | full screen"]
    end

    Graphify --> Distil --> Asset
    Asset -- "bundled, read at open" --> HUD
    HUD --> Shell -- "setMorph(t)" --> Frame
```

Note what is *not* on that diagram: the Go backend at runtime, and the stdio
protocol. The HUD reads a bundled asset and needs neither.

## Why a build-time asset rather than a live read

`graphify-out/` is gitignored and 3.2MB. Reading it at runtime would make the
feature work on exactly one machine — the one where the graph was generated —
and show nothing for every real user. It is also 3,048 nodes against 6,014
edges, which is neither shippable over a JSON-lines stdio protocol nor legible
on a screen.

Distilling at build time fixes all three problems at once and has a fourth
benefit that decided it: with the asset bundled, **the feature needs no
protocol change**. Nothing new crosses the Go↔Dart seam, so this does not
have to be sequenced against protocol work.

## The distiller

`backend/cmd/selfmap`, run by `./run.sh selfmap` beside the existing `proto`
step. Go because this is JSON-shaping tooling that needs no new dependency —
not Python, which is reserved for training models.

It reduces the graph by **subsystem**: the Go package, the Rust crate, the
Python package, the Flutter app. Measured on the current graph, 3,048 nodes
and 6,014 edges reduce to **24 subsystems and 46 cross-edges**.

A unit is kept only if it is a directory holding source. Everything else is
dropped, by this rule in order:

1. `.claude`, `docs`, `.github`, `graphify-out` — how the project is
   developed, not what it is;
2. files at the repository root — `README.md` and friends are not subsystems;
3. paths with no directory component — this is what excludes `backend/go.mod`,
   which the naive reduction otherwise reports as a package sitting beside
   `backend/worker`.

Each node carries:

| field | source | why |
|---|---|---|
| `id`, `label` | directory path | stable across regenerations |
| `language` | Go / Rust / Python / Dart | the four-language split is the story |
| `nodes`, `lines` | counted | relative weight on screen |
| `summary` | **the package doc comment** | see below |
| `x`, `y` | computed at distill time | deterministic, testable, no runtime physics |
| `files` | name + line count per file | what layer 3 drills into; nothing else needs it |

Edges carry `from`, `to`, and `weight` — the real count of calls and imports
between the two subsystems, which is what makes some lines heavier than
others.

### Narration comes from doc comments, not from graphify

graphify extracts `rationale` and `concept` nodes, and the obvious move is to
use them. They are the wrong source: sampling them gives `"@immutable"` and
half-sentences cut out of docstrings. The package doc comments in this
codebase are deliberate, written prose and read exactly as the map wants to
sound. The distiller takes the first paragraph of each package comment.

A node with no doc comment is a failure, not a blank: the golden test below
asserts every kept subsystem has one, so the map cannot ship with a hole in
it.

### Layout

Positions are computed once, at distill time, by a small deterministic
force-directed pass seeded from the edge weights. Runtime physics would make
the map different on every open and impossible to test; a fixed layout is
reproducible, diffable in review, and leaves the animation budget for the
entrance.

## The window: a third frame, not a third animation

The macOS shell has exactly two frames today — `floatingFrame` for the command
bar and `appFrame` for the skills panel — and `setMorph(t)` springs between
them, driven from `app_shell.dart` and queued through `window.dart` so a
settling spring cannot leave a tail of resizes.

Rather than add a parallel animation for a third size, `appFrame()` becomes
`bigFrame()` and returns either the skills-panel rect or the screen's
`visibleFrame`, depending on which large mode is active. Every existing
mechanism — the spring, the queue, the morph, `setAppMode`'s window level —
then works unchanged.

This is the smallest correct change: a few lines of Swift and one flag,
against a second spring that would have to be kept in step with the first.

## The four layers

All four read the same asset. They are layers of one feature, not four
features.

1. **Render.** The map draws and animates in: edges first, then nodes
   settling onto their computed positions.
2. **Narrate.** Clicking a node opens a card with its doc-comment prose, its
   language and size, and its strongest connections by weight.
3. **Drill down.** Clicking again expands a subsystem into its files, with a
   breadcrumb back. One level deep; the asset carries file names and line
   counts per subsystem for this.
4. **Ask.** A search box runs **breadth-first search over the asset, in Dart**,
   and lights the path between two subsystems. Deterministic and offline: no
   model call, so it cannot invent a connection the code does not contain.

   All three cases are defined, because a search box that does something
   surprising on a near-miss is worse than one that does nothing. Naming two
   known subsystems highlights the shortest path between them; naming one
   selects it and its immediate neighbours; naming none leaves the map as it
   was and says so. Matching is on subsystem name and language only — there is
   no fuzzy search, because a wrong guess here draws a line that does not
   exist.

Drawn with `CustomPainter`. No new Flutter dependency.

## Testing

**Go — distiller.** A golden-file test over a fixture graph asserting: the
shape of the output, that every edge's endpoints exist as nodes (no dangling
references), that every kept subsystem has a non-empty summary, and that the
dev-meta directories are excluded. Layout is asserted as reproducible: the
same input gives byte-identical positions.

**Dart — HUD.** Widget tests for open, close on Escape, click-to-narrate,
drill down and breadcrumb back. A unit test for the BFS: a known path
(`worker → sys`) is found and its length is right, and a pair with no
connection returns empty rather than a guess.

**Asset freshness.** The distiller is not run in CI — the committed asset is
the reviewable artifact, the same rule `model.json` and the `.pb.go` files
already follow here.

## Deliberately not in this version

- **No command-bar trigger.** Making "how do you work?" open the HUD needs a
  new Go→Dart protocol event, and a protocol change is the one kind of change
  this repo runs on its own before anything else fans out. The HUD is useful
  opened from the skills grid; the voice trigger is a separate, smaller change
  afterwards.
- **No live task view.** Visualising the `decompose()` tree as a task runs is
  a genuinely good idea and a different feature: different data, different
  lifetime, and it fights the window-hiding that automation does.
- **No runtime graph regeneration.** The map describes the shipped build. A
  map that redrew itself from the running source would be describing a
  codebase the binary was not built from.
