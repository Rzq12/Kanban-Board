#!/bin/bash
# Prepares the workspace for one ticket, then hands over to Claude Code.
set -euo pipefail

: "${TICKET_ID:?}" "${BOARD_URL:?}" "${BOARD_USER:?}" "${BOARD_PASS:?}" "${GH_TOKEN:?}" "${CLAUDE_CODE_OAUTH_TOKEN:?}"
export REPO="${REPO:-}" BRANCH="${BRANCH:-}" TICKET_TITLE="${TICKET_TITLE:-}"

# The agent talks to the board through MCP only. The password goes into the
# MCP config and out of the environment, so the agent has no REST credentials.
auth=$(printf '%s:%s' "$BOARD_USER" "$BOARD_PASS" | base64 -w0)
jq -n --arg url "${BOARD_URL%/}/mcp" --arg auth "Basic $auth" \
  '{mcpServers: {kanban: {type: "http", url: $url, headers: {Authorization: $auth}}}}' > /tmp/mcp.json
chmod 600 /tmp/mcp.json
unset BOARD_PASS auth

cd /work
if [ -n "$REPO" ]; then
  gh auth setup-git
  gh repo clone "$REPO" repo -- --quiet
  cd repo
  git checkout -q -b "$BRANCH"
  git config user.name "Claude (kanban runner)"
  git config user.email "noreply@anthropic.com"
fi

prompt=$(envsubst '$TICKET_ID $REPO $BRANCH $TICKET_TITLE' < /prompt.md)
exec claude -p "$prompt" \
  --permission-mode bypassPermissions \
  --mcp-config /tmp/mcp.json --strict-mcp-config \
  --output-format text
