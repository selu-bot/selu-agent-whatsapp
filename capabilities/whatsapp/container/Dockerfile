# Stage 1: build a static binary.  No C compiler: SQLite and its encryption
# are pure Go.
FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/server ./cmd/probe

# Stage 2: runtime
FROM alpine:3.22

# TLS to WhatsApp depends on a current CA bundle.
RUN apk add --no-cache ca-certificates \
    && mkdir /store && chown 1000:1000 /store

# /probe calls a tool of the running container; see cmd/probe.
COPY --from=build /out/server /out/probe /

# Keep the Go heap under the container's memory limit (192 MB in the
# manifest).  Product choices can be overridden here as WA_* variables; see
# internal/config/config.go.
ENV GOMEMLIMIT=150MiB \
    HOME=/tmp

USER 1000:1000
EXPOSE 50051

ENTRYPOINT ["/server"]
