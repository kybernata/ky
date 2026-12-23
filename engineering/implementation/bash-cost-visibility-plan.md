# Bash cost visibility plan

## I-8 Cost visibility for `bash` (lowest priority, safe to defer)

Post-hoc annotation only: `getrusage(RUSAGE_CHILDREN)` around `Wait` or
`/proc/<pid>/io` deltas, combined with the existing `dropped` flag and a count
of distinct top-level directories visited, to append one factual line to the
result. Note the caveats when implementing: `RUSAGE_CHILDREN` is cumulative
across reaped children so concurrent tools blur it, and no unprivileged
mechanism exists for true visit accounting (`fanotify FAN_MARK_MOUNT` needs
`CAP_SYS_ADMIN`; recursive inotify hits watch limits). This layer cannot prevent
a stall, which is why I-2's mount/fstype predicate carries that risk instead.

- **VETO-5** — I-8 ships or stays deferred. *Default: deferred.*
