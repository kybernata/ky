# Re-derive budgets on switch and keep CLI overrides launch-scoped

| # | Decision | Rationale (short) |
|---|----------|-------------------|
| D4 | **On switch, re-resolve from the catalog:** max-output, context window, compact reserve/recent/output all re-derive from the definition (direct route: `model_budgets`). **CLI overrides are launch-scoped** and are not reapplied — documented. **Exception:** `--auto-compact` (compaction disabled) is owner behavior, not model-derived, and persists across switches (VETO-2). Capacity guardrail re-checked; over-limit is an error that refuses the switch, never a clamp. **Discard the learned accounting ratio** on switch. | Capacity is per-model metadata; a launch flag was an operator statement about the launch pair. Keeping auto-compact off is a behavior preference that must not silently re-enable. The ratio is a fact about one endpoint's tokenizer. |

- **VETO-2** — `--auto-compact` (compaction disabled) persists across
  switches while all model-derived fields re-resolve. *Default: persists.*
