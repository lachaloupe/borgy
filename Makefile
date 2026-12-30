# Nothing is installed on this host: Go and the checks run in containers.
#
#   make build     build borgy, in bin/
#   make dist      build the files of a release, in dist/; VERSION=v1.2.3 says which
#   make generate  regenerate the *.cli.go files (cligen)
#   make lint      check the commit messages, the shell scripts, the generated files and the Go code
#   make test      the unit tests, with the race detector
#   make e2e       the end-to-end checks in e2e/; E2E=e2e/cli.sh runs some only
#   make cover     check the coverage of the last make test and make e2e, together
#   make go        a shell in the Go container; CMD='go mod tidy' runs a command instead

GO_VERSION := $(shell awk '/^go /{print $$2; exit}' go.mod)
GO_IMAGE ?= golang:$(GO_VERSION)@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a
SHELLCHECK_IMAGE ?= koalaman/shellcheck@sha256:c9a9cafadb136460fb5a362f6d111427486be1762adb3493d80a56a53c1cc00f
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0
# The checks run in it, a machine with nothing installed.
E2E_IMAGE ?= alpine:3@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Shared with the container, where a local Go install would keep them.
GO_MOD_CACHE ?= $(HOME)/go/pkg/mod
GO_BUILD_CACHE ?= $(HOME)/.cache/go-build

GO = @mkdir -p $(GO_MOD_CACHE) $(GO_BUILD_CACHE) && docker run --rm $(DOCKER_FLAGS) \
	--user $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src -w /src \
	-v $(GO_MOD_CACHE):/go/pkg/mod \
	-v $(GO_BUILD_CACHE):/cache/go-build \
	-e HOME=/tmp -e GOPATH=/tmp/go -e GOCACHE=/cache/go-build -e GOMODCACHE=/go/pkg/mod \
	-e GOTOOLCHAIN=local -e GOTELEMETRY=off -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 \
	$(GO_IMAGE)

COVER := -cover -covermode=atomic -coverpkg=./...

.PHONY: build dist generate lint test e2e cover go

build:
	$(GO) go build -o bin/ ./cmd/...

# VERSION goes through the environment, not a command, as a tag may be anything.
dist: DOCKER_FLAGS = -e VERSION
dist:
	$(GO) ci/dist.sh

generate:
	$(GO) go generate ./...

LINTS := lint-commits lint-shell lint-generated lint-go lint-static lint-vulns
.PHONY: $(LINTS)

lint: $(LINTS)

lint-commits:
	ci/commits.sh

lint-shell:
	docker run --rm -v $(CURDIR):/src:ro -w /src $(SHELLCHECK_IMAGE) install.sh $(wildcard ci/*.sh e2e/*.sh)

lint-generated:
	$(GO) ci/generated.sh

lint-go:
	$(GO) sh -ec 'test -z "$$(gofmt -l . | tee /dev/stderr)"; go mod tidy -diff; go vet ./...; GOOS=darwin go vet ./...'

lint-static:
	$(GO) go run $(STATICCHECK) ./...

lint-vulns:
	$(GO) go run $(GOVULNCHECK) ./...

test:
	rm -rf cov/unit && mkdir -p cov/unit
	$(GO) env CGO_ENABLED=1 go test -race $(COVER) ./... -args -test.gocoverdir=/src/cov/unit

# Each check runs in a container of its own, several at once with make -j.
E2E ?= $(filter-out e2e/lib.sh,$(wildcard e2e/*.sh))
RUNS := $(E2E:%=run/%)
.PHONY: e2e-build $(RUNS)

e2e: $(RUNS)

# service.sh needs a machine that systemd runs.
run/e2e/service.sh: e2e-build
	@ci/service.sh

# machines.sh needs several.
run/e2e/machines.sh: e2e-build
	@e2e/machines.sh

e2e-build:
	rm -rf cov/e2e cov/shared && mkdir -p cov/e2e cov/shared
	$(GO) sh -ec 'go build $(COVER) -o bin/cover/ ./cmd/...; go build $(COVER) -ldflags "-X github.com/lachaloupe/cli.Version=v1.2.3" -o bin/cover/release/ ./cmd/...; go build $(COVER) -ldflags "-X github.com/lachaloupe/cli.Version=v1.2.4" -o bin/cover/next/ ./cmd/...'

# docker.sh runs jobs in the host's Docker.
DOCKER_SOCKET ?= /var/run/docker.sock
# What its jobs find on the host.
SHARED := $(CURDIR)/cov/shared
run/e2e/docker.sh: E2E_IMAGE = docker:29-cli@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439
run/e2e/docker.sh: E2E_FLAGS = --group-add $(shell stat -c %g $(DOCKER_SOCKET)) -v $(DOCKER_SOCKET):/var/run/docker.sock --entrypoint "" -v $(SHARED):$(SHARED) -e SHARED=$(SHARED)

$(filter-out run/e2e/service.sh run/e2e/machines.sh,$(RUNS)): run/%: e2e-build
	@docker run --rm --init --user $(shell id -u):$(shell id -g) -e HOME=/tmp/home $(E2E_FLAGS) \
		-v $(CURDIR)/bin/cover/borgy:/usr/local/bin/borgy:ro -v $(CURDIR)/e2e:/e2e:ro \
		-v $(CURDIR)/cov/e2e:/cov -e GOCOVERDIR=/cov \
		$(E2E_IMAGE) timeout -s KILL 120 /$*

cover:
	$(GO) sh -ec 'go tool covdata textfmt -i=cov/unit,cov/e2e -o cov/all.txt; ci/coverage.sh cov/all.txt'

go: DOCKER_FLAGS = $(if $(CMD),,-it)
go:
	$(GO) $(or $(CMD),bash)
