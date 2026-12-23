# Show ky in the Herdr sidebar

**Date**: 2026-12-08

## Goal

Show each ky conversation's title, model and activity in Herdr's agents
sidebar.

## Prerequisites

- ky running inside a Herdr pane. Presence is automatic there; no flag is
  needed. The rules are in
  [Herdr agent presence](../../engineering/specs/herdr-presence.md).

## Steps

1. Open your Herdr configuration. Herdr's default sidebar does not show
   metadata titles or custom tokens, and ky never edits this file.
2. Add the ky tokens to the agent rows:

   ```toml
   [ui.sidebar.agents]
   rows = [
     ["state_icon", "agent", "state_text"],
     ["$ky_title"],
     ["$ky_model", "$ky_activity"],
   ]
   ```

   The same token names work for branded clients such as Xy. `$ky_provider`
   is also available.

## Result

The sidebar row of each ky pane shows the conversation title, then the model
and the current activity (a native phase, `compacting`, `held`, `error` or
`idle`). Herdr truncates each token value to 80 characters.

## Troubleshooting

### The title row is empty

An untitled conversation has no title to show. Name the conversation from a
native client (see
[Conversation titles](../../engineering/specs/conversation-titles.md)).

### Values stay stale after ky exits

Metadata expires ten seconds after its last refresh, rather than being cleared
on exit, so a replacement reporter keeps its values.
