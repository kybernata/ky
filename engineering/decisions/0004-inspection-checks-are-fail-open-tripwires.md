# Inspection checks are fail-open tripwires, not boundaries

What it is **not**: containment, a sandbox, or a permission boundary. `bash`
execes with the user's OS-account authority and any path it can name; `find
"$d"` and `xargs` will always reach anywhere. Every check below is a
**tripwire that makes breadth visible and deliberate**, and the shipped framing
in `README.md` ("this is not a sandbox or a workspace permission boundary") and
in the `bash` tool description stays verbatim. A guardrail-shaped check that the
owner believes is a guardrail is worse than the gap, so nothing here may be
documented as one.

Also not in scope: a model-call classifier for command text (rejected, D6); a
`read_bytes` tool (rejected, D5); a `wide` escape hatch on `bash` (dropped this
round, D4); vendor/tree-sitter-style shell parsing (moot — see D2).

- **D3 — `bash`'s check acts only on what it can prove, and fails open
  otherwise.** A wrong refusal teaches the model to route around the check,
  which is strictly worse than the gap it was meant to close.
- **D4 — no `wide` flag on `bash` this round.** The gate is a speed bump by
  design; the override for anything genuinely intended is that the provable set
  is deliberately tiny. Reintroducing `wide` needs an owner veto (§8).

- **D6 — no model-call classifier.** Nondeterministic policy is a policy the
  model cannot learn; it also adds a round trip and a second failure mode per
  command, and needs conversation context to judge correctly. The model's own
  understanding is used where it is cheap and reliable: as a *typed declaration*
  in the schema, compared deterministically — not as a judge of a string.

- **D10 — shipped framing is unchanged.** "Trusted OS-account access, not a
  sandbox" stays in the prompt and in `README.md`; the docs added here describe
  tripwires.

- Fail open, refuse narrow, never silently modify output.
- Do not describe any of this as a boundary. Use "tripwire"/"visible"/
  "deliberate" in docs; the sentence "not a sandbox" stays.

- **VETO-1** — anchor mismatch is a notice + composition mark, never a refused
  launch. *Default: notice.* Argument for refusal: it is the only way a moved
  repo can't silently mis-scope. Argument against: legitimate relocation is the
  common case and resume would break.

- **VETO-7** — reintroducing `wide` on `bash`. *Default: no (D4).* Only revisit
  if I-2's refusals turn out to block legitimate work in practice, which would
  mean the provable set was drawn too wide.
