#!/usr/bin/env bash
# Fail on dead code that no importer of this module can reach: functions in
# internal/ or cmd/ packages, and unexported functions anywhere. Exported
# functions in public packages are API for other modules, so they are only
# reported. scripts/deadcode-allow.txt lists "path/file.go Name" helpers that
# such API still needs.
set -euo pipefail

out=$(deadcode -test ./...)
count=$(printf '%s\n' "$out" | grep -c . || true)
echo "deadcode inventory: ${count} unreachable functions"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	{
		echo "### Deadcode inventory (${count} findings)"
		echo
		echo '```text'
		printf '%s\n' "$out"
		echo '```'
	} >>"$GITHUB_STEP_SUMMARY"
fi

allow=scripts/deadcode-allow.txt
if [ ! -f "$allow" ]; then
	echo "::error::${allow} is missing; restore it (an empty allowlist is a comment-only file). Refusing to pass silently."
	exit 1
fi
violations=$(printf '%s\n' "$out" | awk -v allow="$allow" '
	BEGIN { while ((getline line < allow) > 0) if (line !~ /^(#|$)/) ok[line] = 1 }
	NF {
		split($1, loc, ":"); name = $NF; short = name; sub(/.*\./, "", short)
		if ((loc[1] " " name) in ok) next
		if (short ~ /^[a-z_]/ || loc[1] ~ /(^|\/)(internal|cmd)\//) print
	}')
if [ -n "$violations" ]; then
	echo "::error::Unreachable code outside the public API; delete it (or list a helper public API needs in ${allow}):"
	printf '%s\n' "$violations"
	exit 1
fi
echo "deadcode: no unreachable code outside the public API"
