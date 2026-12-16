# syntax=docker/dockerfile:1

ARG GO_VERSION=1.26.1
FROM golang:${GO_VERSION}-alpine AS builder

ARG SERVICE
ARG VERSION=dev

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    test -n "${SERVICE}" || (echo "SERVICE build-arg is required" >&2; exit 1) && \
    CGO_ENABLED=0 GOOS=linux go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/service \
      "./cmd/${SERVICE}"

FROM gcr.io/distroless/static-debian12:nonroot AS runtime

USER 65532:65532

COPY --from=builder /out/service /service

ENTRYPOINT ["/service"]
