#!/bin/bash
# Generic MsgEditValidator — all params via env from vOps Deploy.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec bash "$SCRIPT_DIR/../../../lib/edit_validator.sh" "$@"
