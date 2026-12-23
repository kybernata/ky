# Switch models only through explicit owner channels

## 3. Decision record

| # | Decision | Rationale (short) |
|---|----------|-------------------|
| D1 | **Surfaces:** engine primitive first; TUI keybinding **F7** is the first surface; native HTTP endpoint (title-style) third. **Rejected:** agent-invoked switch tool; composer/slash-command framework; inline line interception (VETO-1). | Metadata mutation goes through explicit non-message channels (title/compaction precedent). Intercepting composer or inline text would break the verbatim-input invariant for the first time in the codebase. |

| D7 | **Agent-initiated switching is out of scope, documented as rejected.** | A model choosing its own successor breaks "tool outputs are data, not new authority"; it is an authority question, not plumbing. |

- **VETO-1** — inline `kyl` gets no switch surface: line interception
  breaks the verbatim-input invariant and inline has no spare keys; a
  headless owner's channel is the slice 3 endpoint. *Default: no inline
  surface, documented.*
