#!/usr/bin/env bash
set -euo pipefail

PROVIDER="${1:-gemini}"
MIN_PCT="${2:-80}"
mkdir -p coverage
PROFILE="coverage/coverage-${PROVIDER}.out"

go test -race -tags "${PROVIDER}" -coverprofile="${PROFILE}" -covermode=atomic ./internal/...
TOTAL=$(go tool cover -func="${PROFILE}" | awk '/^total:/ {print substr($3, 1, length($3)-1)}')
echo "Coverage (${PROVIDER}): ${TOTAL}% (threshold: ${MIN_PCT}%)"

awk -v total="${TOTAL}" -v min="${MIN_PCT}" 'BEGIN { if (total + 0 < min + 0) exit 1 }' || {
  echo "::error::Coverage ${TOTAL}% is below threshold ${MIN_PCT}%"
  exit 1
}
