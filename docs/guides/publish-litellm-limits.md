# Publishing LiteLLM limits

**Date**: 2026-12-06

## Goal

Make a LiteLLM gateway publish a model's input and output token limits in its
ordinary `/v1/models` listing. LiteLLM can expose useful metadata when the
deployment's `model_info` describes the actual serving configuration.

## Prerequisites

- Operator access to the LiteLLM deployment's model configuration, through the
  operator's normal configuration rollout.
- Verified input and output limits for the serving configuration behind each
  deployment.
- A LiteLLM gateway version that includes ordinary `/v1/models` limit
  enrichment. It was added in upstream
  [PR #30272](https://github.com/BerriAI/litellm/pull/30272) (merged June 17, 2026).
- The ordinary client key, to check the result.

## Steps

1. Add these fields to the existing model entry, preserving its existing
   `litellm_params` and credentials:

   ```yaml
   model_list:
     - model_name: Aboleth
       # Keep your existing litellm_params here unchanged.
       model_info:
         max_input_tokens: 131072 # EXAMPLE ONLY: replace with a verified input limit.
         max_output_tokens: 16384 # EXAMPLE ONLY: replace with a verified output limit.
   ```

   Do not copy these example numbers as Qwen or Aboleth's limits. An input
   ceiling is not necessarily a combined context window; input, reasoning and
   visible output may share a separate total ceiling. Metadata alone does not
   reconfigure the upstream server or prove that the limit is enforced.

2. Give every deployment behind an alias consistent, honest metadata. Group
   aggregation can hide narrower deployments or routing differences.

3. Verify that the running gateway version includes the `/v1/models` limit
   behavior. The current
   [listing implementation](https://github.com/BerriAI/litellm/blob/main/litellm/proxy/utils.py)
   publishes `max_input_tokens` and `max_output_tokens` when known. Setting YAML
   metadata does not guarantee an older release will return those fields.

4. Roll out the configuration through the operator's normal configuration
   rollout.

## Result

Recheck `/v1/models` with the ordinary client key after the operator's normal
configuration rollout. When the gateway includes the limit behavior, the listing
publishes `max_input_tokens` and `max_output_tokens` for the model when known. No admin credential is needed by the client
when the catalog itself exposes the limits.

## Troubleshooting

### `/v1/models` does not return the limits

An older gateway release may not return those fields even when the YAML metadata
is set. Verify that the running gateway version includes the behavior from
[PR #30272](https://github.com/BerriAI/litellm/pull/30272).

### Discovery through `/model/info`

The richer `/model/info` endpoint is permission-dependent; do not grant broad
administrative access just for discovery.

### Codex's `client_version` catalog

Codex's `client_version` catalog is a separate response format, not a generic
discovery switch Ky should impersonate.
