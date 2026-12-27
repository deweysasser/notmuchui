ARG GO_VERSION=1.27.5
FROM golang:${GO_VERSION} AS builder
ARG PROGRAM=nothing
ARG VERSION=development

RUN mkdir /src /output

WORKDIR /src

COPY . .
RUN GOBIN=/output make install VERSION=$VERSION
RUN PROGRAM=$(ls /output); echo "#!/bin/sh\nexec '/usr/bin/$PROGRAM' \"\$@\"" > /docker-entrypoint.sh && chmod +x /docker-entrypoint.sh


# notmuchui runs the notmuch program, so the image has it
FROM debian:trixie-slim
ARG PROGRAM=nothing
RUN apt-get update && apt-get install -y --no-install-recommends notmuch && rm -rf /var/lib/apt/lists/*

COPY --from=builder /output/${PROGRAM} /
USER 1000
ENTRYPOINT [""]
