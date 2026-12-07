#!/bin/bash
set -euo pipefail
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
CHERRI_PROJECT="${CHERRI_PROJECT:-$ROOT/../cherri-shortcuts}"
PYTHON="${PYTHON:-python3}"
case "${1:-}" in
    --unsigned-only)
        "$PYTHON" "$ROOT/shortcuts/build_file_helper.py" "$ROOT/shortcuts/HomeAgent文件助手.cherri" --output "$ROOT/shortcuts/HomeAgent文件助手.unsigned.plist" --cherri-project "$CHERRI_PROJECT"
        ;;
    "")
        "$PYTHON" "$ROOT/shortcuts/build_file_helper.py" "$ROOT/shortcuts/HomeAgent文件助手.cherri" --output "$ROOT/shortcuts/HomeAgent文件助手.shortcut" --cherri-project "$CHERRI_PROJECT" --sign
        ;;
    *)
        echo "Usage: bash shortcuts/build-file-helper.sh [--unsigned-only]" >&2
        exit 2
        ;;
esac
