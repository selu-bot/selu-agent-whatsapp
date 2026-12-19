# Stage 1: build a static binary.  No C compiler: SQLite and its encryption
# are pure Go.
FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/server ./cmd/probe

# Stage 2: what both images run on.
FROM alpine:3.22 AS base

# TLS to WhatsApp depends on a current CA bundle.  The server mounts the
# person's private store over /store; a fresh volume takes the owner of the
# directory it is mounted over, so it has to be there and belong to the
# user the container runs as.
RUN apk add --no-cache ca-certificates \
    && mkdir /store && chown 1000:1000 /store

# Keep the Go heap under the container's memory limit (192 MB in the
# manifest).  Product choices can be overridden here as WA_* variables; see
# internal/config/config.go.
ENV GOMEMLIMIT=150MiB \
    HOME=/tmp

EXPOSE 50051

# Only for trying the skill inside a Selu without an account:
#   docker build --target standin -t selu-cap-whatsapp:standin .
# The stand-in link of the tests takes the place of WhatsApp (cmd/standin).
# This is never the released image: that is the last stage, the default.
FROM build AS build-standin
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/standin ./cmd/standin

FROM base AS standin
COPY --from=build-standin /out/standin /out/probe /
# Items are reported after 2 quiet seconds instead of 30.
ENV WA_COALESCE_QUIET_S=2
USER 1000:1000
ENTRYPOINT ["/standin"]

# Stage 3: the released image.
FROM base

# /probe calls a tool of the running container; see cmd/probe.
COPY --from=build /out/server /out/probe /

USER 1000:1000

ENTRYPOINT ["/server"]
