---
name: Remora — Drafting table
colors:
  # Surfaces: cool porcelain, tinted toward the ink hue (255). Never #fff.
  bg: "oklch(98.4% 0.004 250)"
  surface: "oklch(96.6% 0.006 250)"      # nav rail, panels, table headers
  sunken: "oklch(97.6% 0.005 250)"       # code + log wells
  raised: "oklch(99.3% 0.003 250)"       # popovers, inspector (floating layers only)
  line: "oklch(91% 0.008 250)"
  line-strong: "oklch(84.5% 0.012 250)"
  # Ink: the text system and the primary action. Never #000.
  ink: "oklch(25% 0.04 258)"
  ink-muted: "oklch(46% 0.03 258)"
  ink-faint: "oklch(61% 0.02 258)"       # meta only, never body copy
  ink-contrast: "oklch(98.5% 0.004 250)" # text on ink
  # Vermilion: the red pencil. Selection, linking, focus. Never a status.
  marker: "oklch(60% 0.185 38)"
  marker-strong: "oklch(52% 0.17 36)"    # marker as text/icon on light surfaces
  marker-tint: "oklch(95.2% 0.032 45)"   # linked YAML range, selected node wash
  marker-wash: "oklch(97.6% 0.016 45)"
  # Status: every status also has an icon shape and a word; color is never alone.
  success: "oklch(53% 0.12 155)"
  success-tint: "oklch(95.5% 0.03 155)"
  failed: "oklch(51% 0.19 12)"           # crimson, hue far enough from marker (38)
  failed-tint: "oklch(95.5% 0.025 12)"
  running: "oklch(52% 0.13 235)"
  running-tint: "oklch(95.5% 0.025 235)"
  blocked: "oklch(70% 0.13 78)"          # waiting for a person
  blocked-ink: "oklch(42% 0.09 70)"
  blocked-tint: "oklch(96% 0.04 85)"
  idle: "oklch(62% 0.018 258)"           # queued / waiting / skipped / cancelled (icons: ≥3:1)
typography:
  ui:
    family: "Instrument Sans"
    weights: [400, 500, 600]
  mono:
    family: "Commit Mono"
    weights: [400, 700]
    use: "YAML, logs, commit SHAs, labels, durations — data only"
  scale:
    xxs: "11px"  # meta text: label tags, durations in dense rows
    xs: "12px"
    sm: "13px"
    base: "14px"
    md: "16px"
    lg: "20px"
    xl: "26px"
    xxl: "34px"
  line-height:
    tight: 1.2
    base: 1.5
    code: 1.6
  tracking:
    display: "-0.015em"
    caps: "0.06em"
spacing: [2, 4, 6, 8, 12, 16, 20, 24, 32, 40, 56, 72]
radius:
  xs: "3px"    # chips, label tags, log line highlights
  sm: "5px"    # inputs, buttons, graph nodes
  md: "8px"    # panels, popovers
  lg: "12px"   # login sheet only
shadow:
  float: "0 1px 2px oklch(25% 0.04 258 / 0.06), 0 8px 24px -6px oklch(25% 0.04 258 / 0.14)"
motion:
  fast: "120ms"
  base: "180ms"
  slow: "280ms"
  mark: "900ms"   # the linked-highlight fade, the one long animation
  ease-out: "cubic-bezier(0.22, 1, 0.36, 1)"
layout:
  rail: "216px"
  content-max: "1280px"
  row: "44px"
---

# Rationale

**Brief.** Remora is a self-hosted build server for small platform teams who
run their own machines. It should feel *precise, calm under failure, and
owned*. The first action is connecting a machine and running a pipeline; the
thing people remember is that **the pipeline graph and the YAML are the same
document** — edit either, the other follows, and Remora commits it to Git.

**Reference.** Closest in spirit to a drafting table: Buildkite's build canvas
(DAG + dense list), Harness Pipeline Studio's visual/YAML pairing (and its rule:
the graph pauses while the YAML has errors), Linear's dense left rail. We reject
Jenkins' plugin forms that drift from the file, GitLab's separate visualise tab,
and the dark neon "terminal costume" most CI tools wear.

## Color

Two inks on porcelain, like a technical drawing:

- **Ink navy** is the text system *and* the primary action. Primary buttons are
  solid ink with porcelain text. One primary per view.
- **Vermilion is the red pencil.** It marks *where you are and what is linked*:
  the selected graph node, the YAML range it maps to, the edge you are drawing,
  focus rings, the active nav item. It is never used for a status. This keeps
  "red = failed" unambiguous in a CI tool: failure is **crimson (hue 12) with an
  ✕ shape**, the marker is **vermilion (hue 38) and only ever an outline, tint
  or underline** — never a filled circle.
- Status colors are muted (chroma ≤ 0.19) and always paired with an icon shape
  and a word: success ✓, failed ✕, running ◐ (spinning), blocked ‖ (amber, a
  person must act), idle ○ for queued/waiting/skipped/cancelled.

Contrast (computed by web/scripts, not estimated): ink on bg 15.3:1, ink-muted 6.8:1 (body-safe), ink-faint 3.6:1
(meta text only, never essential), ink-contrast on ink 15.3:1, marker-strong
on bg 5.7:1; every status color clears 4.5:1 as text and idle clears 3:1 as an icon.

## Type

**Instrument Sans** for the interface: narrow enough for dense tables, with a
draftsman's squareness in its terminals; weights 400/500/600 only. Hierarchy is
size and weight, not boxes. **Commit Mono** for code and data — YAML, logs,
SHAs, label tags, durations — because it was designed for code legibility and
its tabular digits keep duration columns aligned. Mono is never decoration.

Base size is 14px: this is a tool you live in, not a marketing page.

## Layout

A fixed 216px rail (Builds, Pipelines, Machines, Settings) and a content area.
Dense rows (44px) separated by hairlines, not cards. Panels appear only where
something floats (popovers, the job inspector). The graph canvas is the one
place we use a pattern: a faint dot grid, because it *is* drawing paper.

Radius scales with size: chips 3px, controls 5px, panels 8px. Elevation
(`shadow.float`) is only for floating layers.

## Signature moment

**The linked mark.** Hover or select a job in the graph → its YAML lines get a
vermilion wash and a pencil mark in the gutter. Put the cursor in YAML → the
node it belongs to gets a vermilion outline. Change the graph (draw an edge,
add a step) → the affected YAML lines flash with the marker tint and fade over
900ms, so you *see* the file being written. Everything else in the product is
quiet; motion elsewhere stays under 200ms and only uses opacity/transform.

## States

Every API-backed view has designed loading (skeleton rows matching the final
layout), empty (what goes here + the one action to fill it), error (what
happened in plain words + retry; never lose typed input), and read-only
(read-scoped tokens see actions disabled with a reason in the tooltip).
