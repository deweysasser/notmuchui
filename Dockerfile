# Static binary, running as a non-root user. notmuchui runs the notmuch program,
# so the image is Debian with notmuch instead of distroless.
ARG GO_VERSION=1.27.5
FROM golang:${GO_VERSION} AS builder
ARG PROGRAM=nothing
# Passed by `make image`; the build context has no .git to derive it from.
ARG VERSION=development

RUN mkdir /src /output

WORKDIR /src

COPY . .
RUN CGO_ENABLED=0 GOBIN=/output make install VERSION="$VERSION"


FROM debian:trixie-slim
ARG PROGRAM=nothing
RUN apt-get update && apt-get install -y --no-install-recommends notmuch ca-certificates && rm -rf /var/lib/apt/lists/*

COPY --from=builder /output/${PROGRAM} /
USER 1000
ENTRYPOINT [""]
