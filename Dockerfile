# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM oven/bun:1.3.14-alpine@sha256:5acc90a93e91ff07bf72aa90a7c9f0fa189765aec90b47bdbf2152d2196383c0 AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile --ignore-scripts
COPY web ./
RUN mkdir -p dist && bun run check && bun run build

FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG TARGETOS TARGETARCH VERSION=dev TAGS=
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -tags "$TAGS" -ldflags "-s -w -X main.version=$VERSION" -o /out/promdraft . \
    && mkdir /out/data

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/promdraft /promdraft
COPY --from=build --chown=65534:65534 --chmod=700 /out/data /data
ENV PROMDRAFT_LISTEN=:9099 PROMDRAFT_DATA_DIR=/data
# The official Prometheus image uses the same user, so both can share files.
USER 65534:65534
VOLUME /data
EXPOSE 9099
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/promdraft", "healthcheck"]
ENTRYPOINT ["/promdraft"]
