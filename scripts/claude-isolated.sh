#!/usr/bin/env bash
# Start Claude Code for this repo with no context from outside it (see
# ai-sessions/README.md): a dedicated config dir (no user-level CLAUDE.md,
# skills, plugins, MCP servers, memory or login), claude.ai connectors off, and
# parent CLAUDE.md files excluded via .claude/settings.local.json. Refuses to
# start if any of that is not in place.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"
export CLAUDE_CONFIG_DIR="${CAMPAIGNIFY_CLAUDE_CONFIG_DIR:-$HOME/.claude-campaignify}"
export ENABLE_CLAUDEAI_MCP_SERVERS=false
python3 -I scripts/sessions/sessions.py preflight --repo "$repo"
exec claude "$@"
