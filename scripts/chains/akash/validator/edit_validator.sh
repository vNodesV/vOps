#!/bin/bash
# Akash — MsgEditValidator (thin wrapper around shared lib)
# Env overrides from vOps; falls back to chain.toml when BINARY/NODE_HOME unset.

set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHAIN_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source=../../../lib/common.sh
source "$SCRIPT_DIR/../../../lib/common.sh"

CFG="$CHAIN_DIR/chain.toml"
if [[ -f "$CFG" ]]; then
  # Only fill gaps — Deploy env wins.
  _cid=$(toml_get "$CFG" "chain_id" 2>/dev/null || true)
  _bin=$(toml_get "$CFG" "binary" 2>/dev/null || true)
  _home=$(toml_section_get "$CFG" "node" "home" 2>/dev/null || true)
  _rpc=$(toml_section_get "$CFG" "ports" "rpc" 2>/dev/null || true)
  CHAIN_ID="${CHAIN_ID:-${_cid:-}}"
  BINARY="${BINARY:-${_bin:-}}"
  NODE_HOME="${NODE_HOME:-${_home:-}}"
  PORT_RPC="${PORT_RPC:-${_rpc:-26657}}"
  export CHAIN_ID BINARY NODE_HOME PORT_RPC
fi

exec bash "$SCRIPT_DIR/../../../lib/edit_validator.sh" "$@"
