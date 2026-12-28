# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG LLM_PROVIDER=gemini

RUN apk add --no-cache ca-certificates

WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -tags "${LLM_PROVIDER}" -trimpath -ldflags="-s -w" \
    -o /out/starcurate-server ./cmd/starcurate-server

FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/starcurate-server /starcurate-server

ENV GOMEMLIMIT=96MiB \
    PORT=8080

USER 65532:65532
EXPOSE 8080

ENTRYPOINT ["/starcurate-server"]
