# Apply model switches at the next model boundary

| # | Decision | Rationale (short) |
|---|----------|-------------------|
| D2 | **Mid-run timing: next-model-boundary.** A switch admitted while the loop is engaged is pending and applies at the next run boundary; admitted while idle it applies immediately. | Runs here are long (serialized tool loops, maintenance); refusing while active would force an interrupt, and interrupts are deliberately consequential here (failed run, held input, unknown-effect warnings). The codebase already has the boundary seam and vocabulary. Cost is bounded: run-scoped snapshots (§4.3) + one pending field. The alternative (refuse-while-active, interrupt-then-switch) is workable but builds the same seam twice if upgraded later — flagged as re-confirmable in §9 since the owner initially leaned toward it. |
