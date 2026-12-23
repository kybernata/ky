# Architecture overview

## Future draft editor boundary

`internal/assembly` owns configuration, extensions, store/engine and native API
lifetime. It accepts an internal frontend runner; it imports neither frontend.
`app` selects the existing full TUI; `lean` selects headless waiting or inline
input/output. Native wire protocols and saved data are unchanged.

Within inline, the unsent draft and input reader belong to the frontend, separate
from engine observation and command admission. Only explicit submission calls
the existing scheduler with a complete immutable message and original operation
identity. A future editor can replace cooked input and add draft redraws to the
single output coordinator without changing the engine, native API, storage or
application composition. Editing during output will require cursor-aware
redrawing and revised signal/input handling in that frontend; it is not already
implemented or a zero-cost option. No speculative public editor/event framework
is introduced now.

The inline observer batches original history with a synchronized live-state
snapshot and output boundary. That boundary distinguishes assistant exchanges
within the same run, so streamed prefixes are reconciled with committed messages
across tool continuations. This is an internal presentation helper, not a new
native incremental/event API. Original history and native receipts remain the
source of evidence.

No public engine/store graph, arbitrary frontend SDK, hot-swapped tools, event
bus or middleware hook families are implied by these entry points. Composer and
tool callbacks execute work; they are not passive event observers.

- **The engine is catalog-blind.** `internal/harness` imports no public
  packages; only `assembly` reads `models.yaml` (`config.LoadModels`,
  `config.Resolve`). Model metadata cannot move into the engine without
  breaking this layering; the switch resolver must be injected.
