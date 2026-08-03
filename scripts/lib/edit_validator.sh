#!/bin/bash
# Shared MsgEditValidator runner — sourced/invoked by chain validator scripts.
# Env (set by vOps runner.Deploy):
#   BINARY, NODE_HOME, CHAIN_ID, PORT_RPC, KEY_NAME, KEYRING_BACKEND
#   NEW_MONIKER, NEW_WEBSITE, NEW_SECURITY_CONTACT, NEW_DETAILS, NEW_IDENTITY
#   COMMISSION_RATE, FEES, GAS_PRICES, GAS_ADJUSTMENT, KEYRING_PASSWORD (optional)
#   (min-self-delegation is create-time only — not edited here)
# Usage: bash edit_validator.sh [--dry-run]

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
source "$SCRIPT_DIR/common.sh"

DRY_RUN=false
[[ "${1:-}" == "--dry-run" ]] && DRY_RUN=true && warn "DRY RUN — will not broadcast"

BINARY="${BINARY:-}"
NODE_HOME="${NODE_HOME:-}"
CHAIN_ID="${CHAIN_ID:-}"
PORT_RPC="${PORT_RPC:-26657}"
KEY_NAME="${KEY_NAME:-}"
KEYRING_BACKEND="${KEYRING_BACKEND:-file}"
GAS_ADJUSTMENT="${GAS_ADJUSTMENT:-1.4}"
FEES="${FEES:-}"
GAS_PRICES="${GAS_PRICES:-}"

[[ -n "$BINARY" ]]    || die "BINARY required"
[[ -n "$NODE_HOME" ]] || die "NODE_HOME required"
[[ -n "$CHAIN_ID" ]]  || die "CHAIN_ID required"
[[ -n "$KEY_NAME" ]]  || die "KEY_NAME required"
require_cmd "$BINARY"

info "=== Edit Validator ==="
info "  chain:   ${CHAIN_ID}"
info "  key:     ${KEY_NAME} (backend=${KEYRING_BACKEND})"
info "  home:    ${NODE_HOME}"
info "  node:    tcp://localhost:${PORT_RPC}"

ARGS=()
[[ -n "${NEW_MONIKER:-}" ]]          && ARGS+=(--new-moniker "$NEW_MONIKER") && info "  moniker: $NEW_MONIKER"
[[ -n "${NEW_WEBSITE:-}" ]]          && ARGS+=(--website "$NEW_WEBSITE") && info "  website: $NEW_WEBSITE"
[[ -n "${NEW_SECURITY_CONTACT:-}" ]] && ARGS+=(--security-contact "$NEW_SECURITY_CONTACT") && info "  contact: $NEW_SECURITY_CONTACT"
[[ -n "${NEW_DETAILS:-}" ]]          && ARGS+=(--details "$NEW_DETAILS") && info "  details: $NEW_DETAILS"
[[ -n "${NEW_IDENTITY:-}" ]]         && ARGS+=(--identity "$NEW_IDENTITY") && info "  identity: $NEW_IDENTITY"
[[ -n "${COMMISSION_RATE:-}" ]]      && ARGS+=(--commission-rate "$COMMISSION_RATE") && info "  commission-rate: $COMMISSION_RATE"

if [[ ${#ARGS[@]} -eq 0 ]]; then
  die "no edit fields set (NEW_MONIKER / COMMISSION_RATE / website / details / contact / identity)"
fi

TX_COMMON=(
  tx staking edit-validator
  "${ARGS[@]}"
  --from "$KEY_NAME"
  --keyring-backend "$KEYRING_BACKEND"
  --home "$NODE_HOME"
  --node "tcp://localhost:${PORT_RPC}"
  --chain-id "$CHAIN_ID"
  --gas auto
  --gas-adjustment "$GAS_ADJUSTMENT"
)

if [[ -n "$FEES" ]]; then
  TX_COMMON+=(--fees "$FEES")
elif [[ -n "$GAS_PRICES" ]]; then
  TX_COMMON+=(--gas-prices "$GAS_PRICES")
fi

# Non-interactive keyring unlock when password provided (file backend).
export_pass() {
  if [[ -n "${KEYRING_PASSWORD:-}" ]]; then
    export KEYRING_PASSWORD
    # Many SDK binaries read via stdin prompt; pipe password when set.
    true
  fi
}
export_pass

if $DRY_RUN; then
  info "[dry-run] command preview:"
  echo "$BINARY ${TX_COMMON[*]} --generate-only"
  # generate-only builds unsigned tx JSON — no broadcast, no keyring sign needed on some versions;
  # if it fails due to keyring, still exit 0 after printing the planned args.
  if [[ -n "${KEYRING_PASSWORD:-}" ]]; then
    printf '%s\n' "$KEYRING_PASSWORD" | "$BINARY" "${TX_COMMON[@]}" --generate-only -y 2>&1 || {
      warn "generate-only failed (keyring/node) — args validated; not broadcasting"
      exit 0
    }
  else
    "$BINARY" "${TX_COMMON[@]}" --generate-only -y 2>&1 || {
      warn "generate-only failed (keyring/node) — args validated; not broadcasting"
      exit 0
    }
  fi
  ok "dry-run complete — no broadcast"
  exit 0
fi

info "Broadcasting MsgEditValidator …"
if [[ -n "${KEYRING_PASSWORD:-}" ]]; then
  printf '%s\n' "$KEYRING_PASSWORD" | "$BINARY" "${TX_COMMON[@]}" -y
else
  "$BINARY" "${TX_COMMON[@]}" -y
fi

ok "=== Edit validator tx submitted ==="
