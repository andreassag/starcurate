#!/usr/bin/env bash
set -euo pipefail

UNFORMATTED=$(gofmt -s -l .)
if [ -n "${UNFORMATTED}" ]; then
  echo "The following files are not formatted with gofmt -s:"
  echo "${UNFORMATTED}"
  exit 1
fi
