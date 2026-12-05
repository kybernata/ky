# Local private input: experimental checkpoint

This branch preserves a tested engineering prototype, not a production-ready
secret facility. It is intentionally unmerged; preserving it does not authorize
real credential collection, deployment or further implementation.

- Branch: `experiment/local-private-input` in `kybernata/ky`.
- Original base: `335fb47e29537d6eba3864927a6b2ae2f6b1efa6`.
- Follow-up: [BDS-286: Evaluate local ephemeral private input for supported Ky use](https://linear.app/beausimensen/issue/BDS-286/evaluate-local-ephemeral-private-input-for-supported-ky-use).
- [Application API and complete synthetic example](application.md#local-ephemeral-private-input).
- [Feasibility review and evidence](https://ampcode.com/artifacts/ky-private-input-feasibility-f6c9ed9f-2ae1-4f63-a8e0-3a4a97e18805).
- [Discussion and authorizations](https://ampcode.com/threads/T-01a241b8-896c-70a1-b9bb-10c133f3ca26).

The Amp links follow their thread's access rules. This document is the
self-contained repository handoff; access to those links is not needed to
understand the scope or run the kept regression tests.

## What the code does

Trusted compiled tool handlers receive `Call.RequestPrivateInput(ctx, prompt)`.
The runtime binds each memory-only request to the execution, run, tool call and
registered consumer. Answers are accepted at most once for the exact live
request; cancellation, handler return, frontend detach and owner close end it.
Nothing restores or replays private answers on resume. Delivery is not evidence
that the consumer's operation completed.

Full and inline frontends announce the requester and offer Ctrl+S masked entry
separate from the ordinary draft. Enter delivers; Ctrl+C cancels (Esc also in
the full frontend). After settlement, input is discarded until explicit Ctrl+S
dismissal. The full form wraps and scrolls complete requester/purpose details.
Headless or redirected input/output has no private-answer surface. Stock tools
do not acquire a generic model-facing secret tool.

## The trust boundary is deliberate

Ky, the compiled consumer, terminal and OS account are trusted. The consumer
receives plaintext and can leak it through output, errors, logging, files or
child processes. Ky does not scrub arbitrary consumer results. Request identity
is in-process routing, not authenticated human identity. Existing tools and
permissions are unchanged.

Ephemeral means no intentional answer persistence, not secure memory erasure.
Memory zeroization, swap/core-dump protection, crash guarantees, terminal capture
protection and isolation from malicious same-account execution are not provided.
Masking also exposes some length/timing information.

Durable stores, environment injection, credential brokers/proxies, private-file
grants and remote Kybernata routing are outside this checkpoint. If execution
itself must not know a credential, use a separately protected credential holder
and a constrained operation API. That is a different boundary, not a polishing
task for this callback.

## Evidence at preservation

All input and providers used for verification were synthetic. No real credential
or live provider was used. The following passed on the Linux development orb:

```sh
nix develop --command make check
nix develop --command make race
git diff --check
```

Kept tests in `internal/{harness,inline,tui}/private_input_test.go` cover exact
consumer delivery, binding mismatches, duplicate/concurrent answers, cancellation,
handler expiry, owner close, unavailable/detached surfaces, safe-consumer payload
exclusion from model/history/native/store paths, masking and draft preservation.
The full-TUI test reaches complete long request details at 80×12, 36×8 and 36×1
terminal cells, including their distinguishing suffixes.

The Go example extracted from `docs/application.md` compiled. Actual synthetic
full/inline terminal interactions and wide/narrow rendered states were inspected;
navigation was recorded. Disposable verification services were stopped.
Separate synthetic controls confirmed that returning the answer in tool output
or an error persists it in history, and that inherited environment values are
readable by Ky's bash tool. Those controls are experiment evidence, not claims of
output redaction or environment isolation in the kept implementation.

These checks do not establish real-consumer safety, a stable supported API,
cross-platform terminal compatibility or universal absence of leakage.

## Before supported use

1. Select a concrete application-owned consumer and confirm that the trusted-runtime
   claim is sufficient for its workflow.
2. Review its arguments/destinations, output, errors, logs and process handling;
   verify safe and deliberately leaking controls with synthetic data. Obtain a
   separate decision before using real credentials.
3. Exercise representative supported native terminals and lifecycle/resize/paste
   cases beyond the tested Linux PTY/browser-terminal arrangements.
4. Decide the public callback/error/lifecycle contract and supported-platform
   expectations. Reconcile this checkpoint with current Ky and rerun the suite.
5. Make a separate merge/release decision based on workflow value. Retaining,
   simplifying or discarding the prototype are valid outcomes.

Treat the branch as a reproducible checkpoint, not a continuously rebased
maintenance obligation. Do not infer approval to merge or publish a release from
its preservation. Unrelated Linear cleanup is not part of this work.
