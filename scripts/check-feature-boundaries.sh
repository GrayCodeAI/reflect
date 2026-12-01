#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

failed=0

# Prefer ripgrep, but fall back to grep so the guard cannot silently pass on
# machines without rg.
if command -v rg >/dev/null 2>&1; then
  search() { rg -n "$1" internal/features --glob '*.go' --glob '!**/*_test.go'; }
else
  search() { grep -rnE "$1" internal/features --include='*.go' | grep -vE '_test\.go:'; }
fi

if search '"github\.com/GrayCodeAI/reflect/cmd'; then
  echo "feature packages must not import the CLI composition root" >&2
  failed=1
fi

if search '"github\.com/GrayCodeAI/reflect/internal/features/'; then
  echo "feature packages must not import one another directly; use contracts or platform seams" >&2
  failed=1
fi

if search '"charm\.land/(bubbletea|bubbles|lipgloss)'; then
  echo "feature packages must not own Bubble Tea or terminal-rendering orchestration; keep it in cmd" >&2
  failed=1
fi

if ((failed)); then
  exit 1
fi

echo "Reflect feature boundary guard passed"
