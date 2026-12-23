# Run ky against an office LiteLLM gateway

**Date**: 2026-12-08

## What you will build

A ky build from the checkout, running in your task directory against your
office LiteLLM gateway, with the API key kept out of your shell history. No
configuration file is required.

## Prerequisites

- The ky checkout and Nix with flakes (see the README's Develop section).
- Your LiteLLM API prefix, a gateway model alias, and your LiteLLM API key.
- The gateway speaks OpenAI-compatible **Chat Completions**; ky's first
  provider path does not use Responses or Anthropic Messages.

## Steps

### 1. Collect the three settings

| Setting | Value |
| --- | --- |
| `KY_BASE_URL` | Your LiteLLM API prefix, typically `https://your-office-gateway/v1`. ky appends `/chat/completions`; do not include that suffix yourself. |
| `KY_MODEL` | The gateway alias from your existing configuration, such as `Aboleth`, `Roc` or `Wyvern`, rather than the underlying Qwen model name. |
| `KY_API_KEY` | Your LiteLLM API key. Alternatively, keep the existing `LITELLM_API_KEY` variable and launch with `--key-env LITELLM_API_KEY`. |

### 2. Build ky

From the checkout:

```sh
nix develop --command make build
```

### 3. Configure and launch

In Bash:

```bash
export KY_BASE_URL='https://your-office-gateway/v1'
export KY_MODEL='Aboleth' # Example alias; select the one you want to use.
read -r -s -p 'LiteLLM API key: ' KY_API_KEY
printf '\n'
export KY_API_KEY
KY_BIN="$(pwd)/.amp/bin/ky"
# Change to your intended task directory before launching:
# cd /path/to/your/workspace
"$KY_BIN"
```

The hidden prompt keeps the key out of shell command history. ky prints
`Session: <conversation ID>` on stderr and opens the terminal interface.

## What you learned

- ky needs only `KY_BASE_URL`, `KY_MODEL` and a key variable to run.
- Environment variables are inherited by tools running as your account: this
  is trusted local execution, not secret isolation from the bash tool.
- `.envrc` only activates the development shell and does not load
  credentials.
- HTTPS uses normal system certificate verification. Install your office CA
  in the workstation's trust store if needed, rather than disabling
  verification.
- There is no automatic provider or account fallback.

## Next steps

- [Publish LiteLLM limits](../guides/publish-litellm-limits.md) so ky can size
  context for your aliases.
- [Provider-owned models and budgets](../../engineering/specs/provider-models.md)
  to name the gateway once in `models.yaml`.
- [CLI reference](../../engineering/reference/cli.md) for every flag.
