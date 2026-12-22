#!/bin/bash
# Prepares the workspace for one ticket, then hands over to Claude Code.
set -euo pipefail

: "${TICKET_ID:?}" "${BOARD_URL:?}" "${BOARD_USER:?}" "${BOARD_PASS:?}" "${CLAUDE_CODE_OAUTH_TOKEN:?}"
# No GitHub token in here: the runner cloned the repo into /work/repo on the
# host, and it pushes the branch and opens the PR from the bundle written below.
export REPO="${REPO:-}" BRANCH="${BRANCH:-}" TICKET_TITLE="${TICKET_TITLE:-}" PR_URL="${PR_URL:-}"

# The agent is told to use the board through MCP only. The password moves from
# the environment into the MCP config. This keeps it out of child processes'
# env, but the agent can still read that file: it is not a security boundary.
auth=$(printf '%s:%s' "$BOARD_USER" "$BOARD_PASS" | base64 -w0)
jq -n --arg url "${BOARD_URL%/}/mcp" --arg auth "Basic $auth" \
  '{mcpServers: {kanban: {type: "http", url: $url, headers: {Authorization: $auth}}}}' > /tmp/mcp.json
chmod 600 /tmp/mcp.json
unset BOARD_PASS auth

mkdir -p /work/out
cd /work
if [ -n "$REPO" ]; then
  [ -d /work/repo/.git ] || { echo "repo tidak disiapkan runner di /work/repo" >&2; exit 2; }
  cd repo
  # A revision continues the branch of the open PR; new work starts at the default branch.
  if [ -n "$PR_URL" ]; then
    base="origin/$BRANCH"
    git checkout -q --no-track -b "$BRANCH" "$base"
  else
    base=origin/HEAD
    git checkout -q -b "$BRANCH"
  fi
  git config user.name "Claude (kanban runner)"
  git config user.email "noreply@anthropic.com"
fi

prompt=$(envsubst '$TICKET_ID $REPO $BRANCH $TICKET_TITLE $PR_URL' < /prompt.md)
set +e
claude -p "$prompt" \
  --permission-mode bypassPermissions \
  --mcp-config /tmp/mcp.json --strict-mcp-config \
  --output-format text
code=$?
set -e

# Hand the new commits to the runner, only if the branch moved past where it started.
if [ -n "$REPO" ] && [ -d /work/repo/.git ]; then
  cd /work/repo
  if [ "$(git rev-list --count "$base..refs/heads/$BRANCH" 2>/dev/null || echo 0)" -gt 0 ]; then
    git bundle create /work/out/repo.bundle "refs/heads/$BRANCH" 2>/dev/null || true
  fi
fi
exit "$code"
