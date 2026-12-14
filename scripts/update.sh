#!/usr/bin/env bash
# Update the faucet: git pull, rebuild, and restart it if it is running
# (with the same arguments). Same as: scripts/faucet.sh update
exec "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/faucet.sh" update "$@"
