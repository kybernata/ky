# Bash cost visibility plan

**Date**: 2026-11-30

**Status**: draft

---

This plan appends one factual cost line to each `bash` result, after the
command has run.

---

## Context

`bash` output capture (`toolOutput` in `internal/harness/tools.go`) keeps a
`dropped` flag when it truncates stored output. This work is the lowest
priority of the scoped-inspection work and safe to defer; it is not built.
It cannot prevent a stall, which is why the mount and filesystem-type rules of the
[bash walk check](../specs/bash-walk-check.md) carry that risk instead.

---

## Settled choices

- **Post-hoc annotation only.** The cost line is added after the command
  ends.
- **Deferred by default.** Whether this ships or stays deferred is an open
  owner decision; the default is deferred.

---

## Steps

### Step 1: Measure the command's cost

Take `getrusage(RUSAGE_CHILDREN)` around `Wait`, or `/proc/<pid>/io` deltas.
Note the caveats when implementing: `RUSAGE_CHILDREN` is cumulative across
reaped children, so concurrent tools blur it, and no unprivileged mechanism
exists for true visit accounting (`fanotify FAN_MARK_MOUNT` needs
`CAP_SYS_ADMIN`; recursive inotify hits watch limits).

### Step 2: Append one factual line to the result

Combine the measurement with the existing `dropped` flag and a count of
distinct top-level directories visited, and append one factual line to the
result.

TODO: name the check that proves each step.

---

## When the work is done

Each `bash` result ends with one factual cost line.
TODO: name the checks that pass and the spec that holds the cost line once it
is built.
