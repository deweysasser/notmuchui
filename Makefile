.PHONY: all test vet dist
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo development)
FLAGS = -trimpath -ldflags="-s -w -X 'github.com/deweysasser/notmuchui/program.Version=$(VERSION)'"

all: vet
	go build $(FLAGS) -o notmuchui .

# A static binary that runs on any Linux of this architecture.
dist:
	CGO_ENABLED=0 go build $(FLAGS) -o dist/notmuchui .
	cd dist && sha256sum notmuchui > notmuchui.sha256

vet:
	go vet ./...

# Runs with notmuch and notmuchmore, as installed or as named, separated by
# colons, in NOTMUCHUI_TEST_PROGRAMS.
test:
	NOTMUCHUI_REQUIRE_PROGRAMS=1 go test -race ./...
