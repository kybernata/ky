# Connect MCP servers

**Date**: 2026-12-08

## Goal

Give the model the tools of an MCP server: a local program over `stdio`, or a
remote Streamable HTTP endpoint.

## Prerequisites

- The MCP server installed (local) or its URL (remote). ky installs nothing.
- For a protected remote server: a bearer token in an environment variable, or
  an OAuth-capable server.

## Steps

1. Create an operator-owned file such as `~/.config/ky/config.d/files.yaml`.
2. Add one entry under `mcp.servers`. For a local server, give the absolute
   command and its arguments:

   ```yaml
   mcp:
     servers:
       files:
         connection:
           transport: stdio
           command: /absolute/path/to/mcp-server-filesystem
           args: [/absolute/path/to/allowed/workspace]
           env:
             EXAMPLE_TOKEN:
               from_env: MY_SERVER_TOKEN
   ```

   For a remote server, give the final URL and its authentication:

   ```yaml
   mcp:
     servers:
       microsoft-docs:
         connection:
           transport: streamable_http
           url: https://learn.microsoft.com/api/mcp
           auth: {type: none}
   ```

   Use `auth: {type: bearer, token: {from_env: DOCS_MCP_TOKEN}}` for an issued
   token, or OAuth as described in
   [MCP OAuth](../../engineering/specs/mcp-oauth.md).
3. Check the effective configuration offline:

   ```sh
   ky --explain-config
   ```

4. Start or reopen ky. Servers activate on ordinary startup and reopen only.

## Result

The model sees the server's tools under names of the form
`mcp_<server>_<tool>_<hash>`. A server that cannot start prints one diagnostic
and leaves other work usable.

## Troubleshooting

### The server's tools do not appear

Check that `mcp.enabled` and the server's `enabled` are not `false`, that the
command path exists, and that every `from_env` variable is set. The server's
own stderr is not printed, because it may hold credentials.

### A remote server changed its tools

The tool list is a startup snapshot. Reopen ky to rediscover it.

All rules, limits and tested protocol versions are in
[MCP tools](../../engineering/specs/mcp-tools.md).
