#!/usr/bin/env bash
set -euo pipefail
mkdir -p /workspace /run/agentbox/context /root/.config/opencode
cron || true
exec sleep infinity
