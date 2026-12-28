#!/usr/bin/env bash
set -euo pipefail

PROVIDER="${1:-gemini}"
IMAGE_TAG="${2:-starcurate:${PROVIDER}}"
MAX_IMAGE_BYTES="${MAX_IMAGE_BYTES:-15728640}" # 15 MiB

if ! command -v docker >/dev/null 2>&1; then
  echo "docker is not installed; skipping container limit smoke test"
  exit 0
fi

echo "==> Building ${IMAGE_TAG} (FROM scratch, Go 1.26)"
docker build --build-arg LLM_PROVIDER="${PROVIDER}" -t "${IMAGE_TAG}" .

IMG_SIZE=$(docker image inspect -f '{{.Size}}' "${IMAGE_TAG}")
echo "Image size (${IMAGE_TAG}): ${IMG_SIZE} bytes ($((IMG_SIZE / 1024)) KiB)"
if [ "${IMG_SIZE}" -gt "${MAX_IMAGE_BYTES}" ]; then
  echo "::error::Image ${IMAGE_TAG} (${IMG_SIZE} bytes) exceeds ${MAX_IMAGE_BYTES} byte limit"
  exit 1
fi

CONTAINER_NAME="starcurate-smoke-${PROVIDER}-$$"
cleanup() {
  docker rm -f "${CONTAINER_NAME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

echo "==> Starting container constrained to 0.07 vCPU / 128 MB RAM"
docker run -d --name "${CONTAINER_NAME}" \
  --cpus=0.07 --memory=128m --memory-swap=128m \
  -p 18080:8080 \
  -e GITHUB_TOKEN=smoke_token \
  -e LLM_API_KEY=smoke_key \
  -e ALLOWED_LISTS="Comparative & microbial genomics" \
  -e STATE_BACKEND=file \
  -e STATE_FILE=/tmp/state.json \
  -e TRIGGER_AUTH_TOKEN=smoke_trigger \
  "${IMAGE_TAG}" >/dev/null

sleep 2
curl -sf http://127.0.0.1:18080/healthz
echo
docker stats --no-stream --format 'CPU={{.CPUPerc}} MEM={{.MemUsage}}' "${CONTAINER_NAME}"
