# Publishing LiteLLM limits

LiteLLM can expose useful metadata when the deployment's `model_info` describes
the actual serving configuration. Add these fields to the existing model entry,
preserving its existing `litellm_params` and credentials:

```yaml
model_list:
  - model_name: Aboleth
    # Keep your existing litellm_params here unchanged.
    model_info:
      max_input_tokens: 131072 # EXAMPLE ONLY: replace with a verified input limit.
      max_output_tokens: 16384 # EXAMPLE ONLY: replace with a verified output limit.
```

Do not copy these example numbers as Qwen or Aboleth's limits. An input ceiling
is not necessarily a combined context window; input, reasoning and visible output
may share a separate total ceiling. Metadata alone does not reconfigure the
upstream server or prove that the limit is enforced. All deployments behind an
alias need consistent, honest metadata; group aggregation can hide narrower
deployments or routing differences.

Ordinary `/v1/models` limit enrichment was added in upstream
[PR #30272](https://github.com/BerriAI/litellm/pull/30272) (merged June 17, 2026).
The current [listing implementation](https://github.com/BerriAI/litellm/blob/main/litellm/proxy/utils.py)
publishes `max_input_tokens` and `max_output_tokens` when known. Verify the running
gateway version includes that behavior: setting YAML metadata does not guarantee
an older release will return those fields. Recheck `/v1/models` with the ordinary
client key after the operator's normal configuration rollout. No admin credential
is needed by the client when the catalog itself exposes the limits. The richer
`/model/info` endpoint is permission-dependent; do not grant broad administrative
access just for discovery. Codex's `client_version` catalog is a separate response
format, not a generic discovery switch Ky should impersonate.
