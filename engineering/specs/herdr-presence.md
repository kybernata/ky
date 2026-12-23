# Herdr agent presence

**Date**: 2026-12-08

**Status**: implemented

---

## Overview

Ky, Kyl and branded clients automatically include the compiled
[`extensions/herdr`](../../extensions/herdr) plugin. Inside a complete
inherited Herdr context it shows the execution in Herdr's agents panel,
projects the conversation title and model as display metadata, and registers a
restart-resume recipe. The shared observer host samples activity every 500 ms,
reports `working` during a run or compaction and `idle` otherwise, and releases
its agent entry on orderly exit. Native messages and terminal input use the
same activity. Idle does not mean a task succeeded.

**Related Documents**:

- [Observation plugins](observation-plugins.md): the public plugin boundary
  this plugin uses
- [Integration status](integration-status.md): the Herdr status item, its
  `resume` values and omission codes
- [Terminal program status](terminal-status.md): the separate OSC 7501 report
- [Conversation titles](conversation-titles.md)

---

## Behavior

### Activation

No activation flag is needed. `HERDR_ENV=1` and nonempty `HERDR_BIN_PATH`,
`HERDR_SOCKET_PATH` and `HERDR_PANE_ID` select that exact inherited pane, never
a default session or directory-based association. Missing or incomplete context
starts no Herdr observer or sampling timer. Other active plugins can still use
the shared sampler. Legacy `--herdr` remains accepted; `--herdr=false` disables
the bundled plugin. Reporting has short timeouts; a missing or failing Herdr
does not stop Ky. State is refreshed every five seconds and after changes; brief
transitions between polls may be missed.

### Titles and metadata tokens

Native conversation titles are projected as display-only pane titles, with an
agent/short-ID fallback when untitled. Operator agent names and pane labels are
not changed. Namespaced `ky_title`, `ky_model`, optional `ky_provider` and
`ky_activity` tokens support Herdr display templates; activity may be a native
phase, `compacting`, `held`, `error` or `idle`, not a tool or delivery outcome.
Metadata refreshes every five seconds and expires after ten seconds without
refresh, rather than clearing a replacement reporter's values on exit.

The shared token names apply to Ky and branded clients such as Xy. Herdr
truncates custom token values to 80 characters; the native title remains
unchanged. Herdr's default sidebar does not show metadata titles or custom
tokens; [Show ky in the Herdr sidebar](../../docs/guides/show-ky-in-herdr.md)
gives the optional row configuration. This runtime never edits Herdr's
configuration.

### Restart-resume recipe

Saved sessions also register structured restart-resume argv. It preserves the
invoked executable variant, absolute store and conversation ID, resolved
provider settings and compaction options, and lean frontend flags. Reopening
creates a new execution; it does not submit a prompt or replay interrupted
tools. Orderly exit releases the recipe; a Herdr restart may reopen a session
still registered when its layout was saved. This is history resume, not
recovery of live process state.

### Validation Rules

- Herdr requires a plain PATH command: the invoked basename must resolve to the
  same executable when registering, and the restored shell must still find it.
- Ephemeral sessions do not advertise resume.
- Herdr rejects apostrophes, control characters, more than 64 arguments or more
  than 8192 argument bytes.
- An incompatible recipe is omitted silently, without disabling presence or
  native work.
- Endpoint userinfo/query/fragment are not saved; credential values are never
  copied.
- Resume requires the intended configuration, assets, credential environment
  and executable to remain available in the restored shell;
  application-specific environment is not snapshotted. Ky's tool cwd comes from
  the saved conversation; Herdr owns restoration of the surrounding shell's
  directory.

---

## Integration Points

### With Herdr

**Data Flow**: no prompts, transcript, tool arguments/results, credential
values or terminal input are sent. The nonsecret resume settings and title are
visible to Herdr and its authorized clients and saved layout. This is not a
native event stream, new-agent launch integration or Moshi-specific hook.
Dependent clients need to update and rebuild against this Ky version to gain
the flag.

```text
ky owner --(500 ms sampled state)--> herdr plugin --(herdr CLI: agent, metadata, release)--> Herdr
```

---

## Revision History

| Version | Date | Changes |
|---------|------|---------|
| 1 | 2026-12-08 | Initial version |
