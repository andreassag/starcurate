#!/usr/bin/env bash
set -euo pipefail

PROVIDER="${1:-gemini}"
MAX_BIN_BYTES="${MAX_BIN_BYTES:-12582912}" # 12 MiB
BIN="bin/starcurate-server-${PROVIDER}"
mkdir -p bin

echo "==> Building static binary (${PROVIDER})"
CGO_ENABLED=0 go build -tags "${PROVIDER}" -trimpath -ldflags="-s -w" -o "${BIN}" ./cmd/starcurate-server

SIZE=$(wc -c < "${BIN}" | tr -d ' ')
echo "Binary size (${PROVIDER}): ${SIZE} bytes ($((SIZE / 1024)) KiB)"
if [ "${SIZE}" -gt "${MAX_BIN_BYTES}" ]; then
  echo "::error::Binary ${BIN} (${SIZE} bytes) exceeds ${MAX_BIN_BYTES} byte limit"
  exit 1
fi

echo "==> Checking provider symbol isolation"
if [ "${PROVIDER}" = "gemini" ]; then
  if go tool nm "${BIN}" 2>/dev/null | grep -q "MistralBatch"; then
    echo "::error::Gemini binary unexpectedly contains MistralBatch symbols"
    exit 1
  fi
else
  if go tool nm "${BIN}" 2>/dev/null | grep -q "GeminiBatch"; then
    echo "::error::Mistral binary unexpectedly contains GeminiBatch symbols"
    exit 1
  fi
fi

echo "==> Running 150-repo RAM/RSS budget test"
go test -v -tags "${PROVIDER}" -run TestResourceBudget150Repos ./internal/pipeline
