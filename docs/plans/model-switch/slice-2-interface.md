# Slice 2 — the real picker and owner feedback

Read `common.md` first. Prerequisite: slice 1 (`slice-1-engine.md`). This
slice changes presentation only — engine semantics from slice 1 are frozen.

## Goal

The F7 surface becomes the real interface: a legible, filterable catalog
picker with honest per-model metadata, plus the owner feedback that makes a
boundary-timed switch observable. And the one engine-capable route that
slice 1's picker did not expose — direct-route model-ID change — gets its
row.

## Work items

### 1. Picker (`internal/tui`)

- Rows built from `ModelSource.Choices()`, showing display names with the
  exact IDs (IDs stay the lookup names — a label never replaces them,
  matching `docs/public-services.md`), the current entry marked, plus
  declared `limits.context_window` / `limits.max_output` and `defaults`
  where the entry declares them, the `supported` status, and the file
  `origin`. Unknown (zero) limits print as unknown, never as zero.
- Type-to-filter across IDs and labels; ↑/↓ and Enter/Esc as in slice 1.
- A final row for **direct-route model-ID change** (engine seam exists
  since slice 1, common D3): free-text entry for a new model ID on the
  launch-resolved base URL and key env, labelled as such so it is never
  confused with catalog entries. It submits through the same
  `SelectModel` path and inherits the same refusal behavior.
- When `ModelSource` is nil or `Choices()` is empty, F7 explains that no
  catalog is configured and offers only the direct-ID row when the route
  is direct. Never a fabricated list.

### 2. Status and feedback

- Pending switch shown in the status area while a run is engaged (from the
  `State` field slice 1 added): "switch queued: <pair>".
- On application: a one-line notice naming the applied pair.
- After a switch, the context readout falls back to the ceiling estimate
  until the new model's first usage report (slice 1's accounting reset).
  Surface this honestly: the readout keeps its meaning; no special state
  is invented, but the slice should verify the readout does not *look*
  measured while it is ceiling-priced. If a distinguishing mark is
  needed, it must be presentational only.
- Help/hints row (`historyHints`) mentions F7 alongside F6.

### 3. Inline `kyl` — decision recorded, not implemented

No inline surface (VETO-1 default): inline lines submit verbatim and there
are no spare keys; a headless owner's channel is the slice 3 endpoint.
This slice *documents* that in `README.md`/`docs/public-services.md` so
the absence is a stated design, not a gap. The owner may still veto the
default (common §9); a veto reopens a line-command design and its
verbatim-invariant tradeoff — do not presume the outcome.

### 4. Documentation

- `README.md` "Run": F7 described with the picker's capabilities.
- `docs/public-services.md`: the direct-ID row, the launch-scoped override
  wording verified against what slice 1 shipped, and the inline note above.

## Tests (`internal/tui`)

- Picker rendering: labels with IDs, current marker, unknown-vs-zero
  limits, origin, unsupported entries rendered and selectable-but-refused
  on apply (refusal surfaces the resolver error).
- Filter behavior across IDs and labels; Enter/Esc; focus discipline and
  draft preservation while the overlay is open.
- Direct-ID row: valid ID applies through `SelectModel`; invalid refuses
  with no state change.
- Pending indicator appears while engaged and clears on application;
  notice text on application; hints include F7.

## Acceptance

- `make check` and `make race` pass.
- A cold catalog (no `models.yaml`) and a rich catalog both render
  honestly; an unsupported entry can be selected and its refusal read.
- Enter text still submits verbatim with the overlay closed; the draft is
  untouched by F7 in every state.
