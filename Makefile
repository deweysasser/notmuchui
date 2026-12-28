.PHONY: test
ifeq ($(shell go env GOOS),windows)
EXE=.exe
else
EXE=
endif

DIST=dist
BINDIR=.

BASENAME=$(notdir $(shell pwd))
PROGRAM=$(BINDIR)/$(BASENAME)$(EXE)
LAST_RELEASE ?=

REPO=$(shell go list | head -n 1)
IMAGE ?= $(BASENAME)
VERSION ?= $(shell ./utils/version.sh)
GO_VERSION ?= $(shell grep '^go ' go.mod | awk '{print $$2}')

# Values that can come from the environment or a CI ref name reach recipes as quoted
# shell variables ("$$VERSION"), never as text expanded into the command line.
export VERSION IMAGE GO_VERSION BASENAME LAST_RELEASE
DOCKER=docker
PACKAGE=$(DIST)/$(basename $(notdir $(PROGRAM)))-$(shell go env GOOS)-$(shell go env GOARCH).zip


# Static, so that the binary runs on any Linux of its architecture
LDFLAGS=-s -w -X '$(REPO)/program.Version=$$VERSION'
export CGO_ENABLED ?= 0

.PHONY: $(PROGRAM) dist

all: $(PROGRAM)

compile: $(PROGRAM)

$(PROGRAM): $(BINDIR)
	mkdir -p $(dir $@)
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(PROGRAM)

package: $(PACKAGE)

$(PACKAGE): $(PROGRAM)

# These next 2 recipes know how to make .zip and .tar files, which are used implicitly in making the package
%.zip:
	mkdir -p $(dir $@)
	zip -j $@ $?

%.tar.gz %.tgz:
	mkdir -p $(dir $@)
	tar -czf $@ -C $(dir $<) $(notdir $<)


# The binary alone, with its checksum, to copy to a server
dist:
	$(MAKE) PROGRAM=$(DIST)/$(BASENAME)$(EXE)
	cd $(DIST) && sha256sum $(BASENAME)$(EXE) > $(BASENAME).sha256

install:
	go install -trimpath -ldflags="$(LDFLAGS)"


image: .Dockerfile.tmp
	$(DOCKER) build -f $< --build-arg GO_VERSION="$$GO_VERSION" --build-arg PROGRAM="$$BASENAME" --build-arg VERSION="$$VERSION" --build-arg BASENAME="$$BASENAME" -t "$$IMAGE" .

.Dockerfile.tmp: Dockerfile
	sed -e "s|^ENTRYPOINT.*|ENTRYPOINT [\"/${BASENAME}\"]|" < $< > $@.tmp
	mv -f $@.tmp $@

# Runs with notmuch and notmuchmore, as installed or as named, separated by
# colons, in NOTMUCHUI_TEST_PROGRAMS. Fails if neither is found.
test:
	NOTMUCHUI_REQUIRE_PROGRAMS=1 CGO_ENABLED=1 go test -race -v ./...

vet:
	go vet ./...

changelog: CHANGELOG.md
CHANGELOG.md: .chglog/config.yml
	git chglog $${LAST_RELEASE:+"$$LAST_RELEASE"} >$@

.chglog/config.yml: go.mod
	sed -i.bak -e "s|repository_url:.*|repository_url: https://$(REPO)|" $@

hooks: .git/hooks/pre-commit

.git/hooks/pre-commit: .pre-commit-config.yaml
	pre-commit install
	pre-commit install --hook-type commit-msg


info::
	@printf 'BASENAME=%s\nPROGRAM=%s\nVERSION=%s\nIMAGE=%s\n' "$$BASENAME" "$(PROGRAM)" "$$VERSION" "$$IMAGE"


update-repo:
	./utils/update-repo.sh $(NEWREPO)

tools:
	go install honnef.co/go/tools/cmd/staticcheck@latest
	go install github.com/go-critic/go-critic/cmd/gocritic@latest
	go install github.com/securego/gosec/v2/cmd/gosec@latest
