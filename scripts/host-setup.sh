#!/usr/bin/env bash
set -euo pipefail
if ! iptables -C DOCKER-USER -d 169.254.0.0/16 -j DROP 2>/dev/null; then
  iptables -I DOCKER-USER -d 169.254.0.0/16 -j DROP
fi
if command -v netfilter-persistent >/dev/null 2>&1; then
  netfilter-persistent save
fi
