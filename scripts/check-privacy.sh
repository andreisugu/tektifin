#!/usr/bin/env bash
# Fails when a tracked file leaks personal infrastructure details or a real key.
#
# Searches every tracked file with `git grep` for private IPs, hostnames,
# router/personal names, the pre-scrub route labels, and PEM private keys.
# Only this script is excluded (it necessarily contains the patterns).
set -u

cd "$(git rev-parse --show-toplevel)" || exit 2

PATTERN='100\.78\.44\.54|100\.75\.100\.81|192\.168\.10\.|dutchfrankie|\bcudy\b|cudy_|direct-cudy|oracle-agent|oracle-proxy|\boracle\b|flexarr|\bteo\b|pebblefin|restlessstone|BEGIN.*PRIVATE KEY'

out=$(git grep -inE -- "$PATTERN" -- ':!scripts/check-privacy.sh')
status=$?

if [ "$status" -eq 0 ]; then
  echo "privacy check FAILED: private infrastructure details in tracked files" >&2
  printf '%s\n' "$out" >&2
  exit 1
fi

if [ "$status" -ne 1 ]; then
  echo "privacy check could not run: git grep exited $status" >&2
  exit 2
fi

echo "privacy check OK"
exit 0
