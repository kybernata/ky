# Slice 3 — the native protocol and receipts

Read `common.md` first, especially §6 (the D5 tie this slice completes).
Prerequisite: slice 1. Independent of slice 2.

## Goal

A native client of a running owner — a peer, a `kyl -headless` owner's
attached client, a branded integration — can switch the owner's model with
the same admission, idempotency and conflict discipline the title protocol
established, reusing slice 1's application path unchanged.

## Work items

### 1. Receipts (the D5 "C" half)

`internal/harness`, mirroring the title family
(`title.go`, `title_commands`, `ErrTitleRevision`):

- `SelectCommand`: `{caller_id, command_id, target, provider, model}` with
  `provider` explicitly empty-able for the direct route. Conflict
  semantics: an **expected-current-pair** field (VETO-4 default) mirrors
  the title revision check without inventing a new revision counter —
  `/v2/state` already reports the current pair.
- One additive table (`CREATE TABLE IF NOT EXISTS` in `OpenStore`, the
  `title_commands` precedent; no rewrite of existing rows).
- Idempotent replay: same caller/key returns the original receipt; a
  different body for the same key is a conflict error; the family key is
  store-wide like title's.
- The receipt reports the **admission decision** — `applied` (loop was
  idle), `pending` (applies at the next boundary), or a refusal with the
  resolver's error. It never claims the model was used; application truth
  stays in `model_switch` records, reachable through the history API.
  `reason: "native_command"` rides the record field slice 1 reserved.
- Supersede: a second admitted switch supersedes a pending one; receipts
  and records remain truthful about which one applied.

### 2. Endpoints (`internal/harness/native.go`)

- `POST /v2/model` admitting a `SelectCommand` (strict decoding:
  `DisallowUnknownFields`, no trailing JSON — the v2 discipline).
- `GET /v2/model/receipt` replaying by `caller_id`/`command_id`.
- `GET /v2/state` already carries the pair and (since slice 1) the pending
  switch; no new read endpoint is needed.

### 3. Capabilities

`Capabilities` gains `model_protocol: "ky-model-v1"` alongside
`title_protocol: "ky-title-v1"` (`messaging.go`), so a sending client can
verify support before composing a switch — the runtime checks live
capabilities rather than trusting a claim, as with messaging offers.

### 4. Authority note (documented, not new machinery)

Socket access is the existing authority boundary: a 0600 socket in a 0700
directory, and any client that can already admit messages or interrupts
can admit a switch. Switching is not a privilege escalation beyond
existing command admission; the expected-current-pair check is
lost-update protection, not authentication. State this in the docs.

## Documentation

- `docs/native.md`: the two endpoints, the admission-vs-application
  distinction, capabilities field, receipt/replay/conflict semantics, and
  the authority note.
- `docs/public-services.md`: cross-reference; headless owners switch
  through the endpoint (this is inline `kyl`'s channel per VETO-1).
- `README.md`: one sentence where `--list-models`/title endpoints are
  described.

## Tests (`internal/harness`)

Fixtures only (common §7):

1. Admission while idle: receipt says `applied`; the pair is live and
   saved; `model_switch` records exist.
2. Admission while engaged: receipt says `pending`; application at the
   boundary; records carry `reason: "native_command"`.
3. Idempotent replay of both; conflict on a different body for the same
   key; store-wide family key.
4. Expected-pair mismatch refuses with no change (a second client's
   switch between read and write is the scenario).
5. Refusals (unknown pair, unsupported API, unset definition key env,
   capacity) return the error and change nothing.
6. Capabilities advertise `model_protocol`; a v1-only owner does not
   advertise it.
7. `kyl -headless` end-to-end: an attached client switches the owner via
   the socket; boundary application observable through `/v2/state`.

## Acceptance

- `make check` and `make race` pass; no new listening sockets in tests
  (in-process HTTP against the mux, per the fixture discipline).
- The title protocol and the switch protocol are structurally parallel:
  same receipt table pattern, same conflict/replay semantics, same strict
  decoding — a reader of `docs/native.md` should recognize the family.
