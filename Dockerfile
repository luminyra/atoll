# Build from the Luminyra workspace root, so that atoll compiles against the
# local libraries listed in go.work rather than published releases:
#
#	docker build -f atoll/Dockerfile ..        (from the atoll directory)
#
# Dockerfile.dockerignore keeps the rest of the workspace out of the context.
FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS build

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
ENV CGO_ENABLED=0

WORKDIR /src
COPY . .
WORKDIR /src/atoll
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/atoll ./cmd/atoll

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY --from=build /out/atoll /atoll
USER 65532:65532
EXPOSE 8080/tcp 9100/tcp
ENTRYPOINT ["/atoll"]
CMD ["-config", "/etc/atoll/atoll.toml"]
