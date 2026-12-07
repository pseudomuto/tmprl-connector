# 1. Record architecture decisions

- Status: Accepted
- Date: 2026-12-07

## Context

`AGENTS.md` lists the rules the code must follow, especially its security invariants, but mostly not why. The reasons
lived in design documents that aren't committed and in one maintainer's local agent memory. Nobody else could read
them, and an agent starting fresh couldn't tell a deliberate choice from an accident, so new work could quietly
contradict an earlier decision.

## Decision

We record architecture decisions as ADRs in `docs/adr/`, one file per decision, numbered and never reused. The
[README](README.md) says when a change needs one, the lifecycle, and the index, whose "Areas" column lists the paths
each ADR governs.

`AGENTS.md` stays the rulebook; ADRs hold the reasoning, and an `AGENTS.md` rule that comes straight from an ADR links
to it. `AGENTS.md` tells agents to read the ADRs for the areas they touch, to stop and flag a change that would
contradict an accepted one, and to draft a `Proposed` ADR when they make an architectural choice.

An accepted ADR changes only in its status lines; changing a decision takes a new ADR that supersedes it. That keeps
the history readable and makes a reversal a visible act instead of an edit.

We backfilled the big decisions made before this one, from the design documents they came from.

## Alternatives considered

- **Only new decisions, no backfill.** Cheapest, but the decisions most likely to be contradicted are the existing
  ones.
- **An ADR behind every `AGENTS.md` invariant.** Thorough, but many small near-duplicates, and a lot to review.
- **Front matter on each ADR and a `dev` task that lists the ADRs for changed files.** More precise than an index,
  but tooling to maintain for a dozen files. Worth revisiting if the index gets hard to keep current.
- **`// See ADR-N` comments in code.** Hard to miss while editing, but scattered, and they go stale silently.
- **Moving the invariants into ADRs.** Shrinks `AGENTS.md`, but an agent would have to open many files to learn the
  hard rules, which works against not contradicting them.

## Consequences

- Reasons are shared through git, and reviews can ask "which ADR covers this?"
- The index is kept by hand: adding or superseding an ADR means updating it in the same change.
- Two places can drift: an `AGENTS.md` rule and its ADR. `AGENTS.md` wins for what the code must do; a rule that no
  longer matches its ADR's decision needs a superseding ADR.
- Design documents stay uncommitted. An ADR carries only the decision and its reasons, not the implementation plan.
