#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo_root="$(cd "$script_dir/.." && pwd)"
cd "$repo_root"

max_lines="${1:-500}"
if ! [[ "$max_lines" =~ ^[0-9]+$ ]] || [[ "$max_lines" -le 0 ]]; then
  echo "invalid max_lines: $max_lines" >&2
  exit 2
fi

is_code_file() {
  local path="$1"
  case "$path" in
    vendor/*|*/vendor/*) return 1 ;;
  esac
  case "$path" in
    *.go|*.js|*.mjs|*.cjs|*.ts|*.tsx|*.jsx|*.css|*.scss|*.html|*.htm|*.sh|*.bash|*.ps1|*.awk|*.py|*.sql|*.vue|*.svelte)
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

count_file_lines() {
  awk 'END { print NR }' "$1"
}

violations=()
checked=0
while IFS= read -r -d '' path; do
  if [[ ! -f "$path" || -L "$path" ]]; then
    continue
  fi
  if ! is_code_file "$path"; then
    continue
  fi
  checked=$((checked + 1))
  lines="$(count_file_lines "$path")"
  if [[ "$lines" -gt "$max_lines" ]]; then
    violations+=("$(printf '%6d  %s' "$lines" "$path")")
  fi
done < <(git ls-files --cached --others --exclude-standard -z)

if [[ "${#violations[@]}" -gt 0 ]]; then
  echo "Found ${#violations[@]} code file(s) exceeding ${max_lines} lines:" >&2
  printf '%s\n' "${violations[@]}" | sort -rn >&2
  exit 1
fi

echo "OK: ${checked} code file(s) checked, all <= ${max_lines} lines."
