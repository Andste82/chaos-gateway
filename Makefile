# Chaos Gateway — developer entry points. `make help` lists the targets.
#
# Test levels (docs/development.md, plan §4.5):
#   make test             level 0: unit tests, no root, every commit
#   make test-examples    the example suites for pytest and Jest (clients/examples) against a simulated gateway
#   make test-docs        the examples of the user documentation (docs/) run against a simulated gateway
#   make test-testbed     levels 1/1b: the namespace testbed, directly or in a VM, chosen automatically
#   make test-vm          level 1b: always in a QEMU VM (the unprivileged devcontainer)
#   make test-privileged  level 1: directly (needs a privileged container or a VM)
#   make vm-up / vm-test / vm-exec / vm-down   the fast loop: one persistent VM, many runs

SHELL := /bin/bash
.DEFAULT_GOAL := help

GO      ?= go
# govulncheck (make vuln), run with go run at this version; Renovate keeps it current
GOVULNCHECK_VERSION ?= v1.11.0
PKG     := github.com/Andste82/chaos-gateway
VENV    := .venv
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X $(PKG)/internal/version.Version=$(VERSION) -X $(PKG)/internal/version.Commit=$(COMMIT) -X $(PKG)/internal/version.Date=$(DATE)

# the race detector needs cgo, i.e. a C compiler
RACE := $(shell command -v gcc >/dev/null 2>&1 && echo -race)

.PHONY: help tools generate generate-go generate-web generate-python \
        check-spec check-generated check-clients check-compose compose lint vuln test fuzz test-web test-examples test-docs test-testbed test-vm test-appliance test-appliance-upgrade \
        test-privileged vm-up vm-down vm-status vm-test vm-exec test-arm64 test-e2e build build-web dev image image-local clean

help: ## list the targets
	@awk -F ':.*## ' '/^[a-zA-Z0-9_-]+:.*## /{printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# ---- setup ------------------------------------------------------------------------------------

# The tooling is installed on demand: the targets below depend on these stamp files, so a clean
# checkout works with `make test` or `make check-spec` right away. `make tools` installs both.
PYTOOLS := $(VENV)/.installed
WEBDEPS := web/node_modules/.installed

$(PYTOOLS): tools/requirements.txt
	python3 -m venv $(VENV)
	$(VENV)/bin/pip install -q -r tools/requirements.txt
	touch $@

$(WEBDEPS): web/package-lock.json
	cd web && npm ci
	touch $@

tools: $(PYTOOLS) $(WEBDEPS) ## install the Python tooling (.venv) and the web dependencies

# ---- code generation (api/openapi.yaml is the source of truth) ---------------------------------

generate: generate-go generate-web generate-python ## regenerate all code from api/openapi.yaml

generate-go: ## Go model types and Gin server interface (committed)
	$(GO) tool oapi-codegen -config api/oapi-codegen-model.yaml api/openapi.yaml
	$(GO) tool oapi-codegen -config api/oapi-codegen-server.yaml api/openapi.yaml

generate-web: $(WEBDEPS) ## Vue Query hooks, Zod schemas and the plain TypeScript client (not committed)
	cd web && npx orval --config orval.config.ts

generate-python: $(PYTOOLS) ## Python client (not committed)
	PATH="$(CURDIR)/$(VENV)/bin:$$PATH" $(VENV)/bin/openapi-python-client generate \
	  --path api/openapi.yaml --output-path clients/python/chaosgw-client \
	  --config clients/python/config.yml --overwrite

# ---- checks -----------------------------------------------------------------------------------

check-spec: $(PYTOOLS) ## the spec validates and the examples match their schemas
	$(VENV)/bin/python api/examples/validate.py

check-generated: generate-go check-compose ## the committed generated Go code and deploy/compose.yaml are current and everything compiles
	git ls-files --error-unmatch internal/model/model.gen.go internal/apiserver/server.gen.go >/dev/null
	git diff --exit-code -- internal/model internal/apiserver
	$(GO) build ./...

compose: ## make deploy/compose.yaml from the compose files of the containers (tools/composegen)
	$(GO) run ./tools/composegen

check-compose: ## deploy/compose.yaml is what the compose files of the containers give
	$(GO) run ./tools/composegen -check

check-clients: generate-web generate-python ## the generated TypeScript and Python clients compile
	cd web && npx vue-tsc --noEmit -p tsconfig.json
	web/node_modules/.bin/tsc -p clients/typescript/tsconfig.json
	$(VENV)/bin/pip install -q clients/python/chaosgw-client
	$(VENV)/bin/python -c "import chaosgw_client; print('python client imports:', chaosgw_client.__name__)"

lint: $(WEBDEPS) ## golangci-lint and the TypeScript type check
	golangci-lint run ./...
	cd web && npm run typecheck

vuln: ## govulncheck: the known vulnerabilities the code reaches, in the modules and in the Go version of go.mod
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# ---- tests ------------------------------------------------------------------------------------

# internal/api alone needs 23 to 25 minutes under -race on six cores (nearly ten on a small machine in the early phases), so the
# timeout of go test is 40 minutes
test: test-web ## level 0: Go unit tests (no root) and the web unit tests
	$(GO) test $(RACE) -count=1 -timeout 40m ./...

# Fuzz targets, one `go test -fuzz` run each (Go runs one target per invocation), as package:target. The executor's interface is
# the boundary between the unprivileged API and the privileged container (docs/development.md, "Security hardening (M29)"): the
# decoder, the request handling, the connection with its handshake, the capture request and the capture filter. FUZZTIME is per target:
# the default 60s makes the seven targets 7 minutes in CI; the nightly workflow uses a longer time. Every target runs even when one
# fails (a crasher in the first must not hide the others); the exit status is 1 if any failed.
# The targets of FUZZ_ROOT_TARGETS need CAP_NET_RAW to reach what they test (FuzzCaptureOpenFiles: without it a capture fails at the raw
# socket before it makes a file, so only the check of the directory is fuzzed): they run behind FUZZ_ROOT_CMD, a command that starts
# its arguments as root, e.g. `sudo -E env PATH=$PATH HOME=$HOME`. It is empty by default, then they run like the others. They come
# last: root makes files in the Go build cache that the user cannot write to, and a later unprivileged target would meet them.
FUZZTIME ?= 60s
FUZZ_TARGETS := ./internal/executor:FuzzDecode ./internal/executor:FuzzFrame ./internal/executor:FuzzConn ./internal/executor:FuzzCaptureOpen ./internal/capture:FuzzFilter ./internal/ntpserver:FuzzPacket ./internal/executor:FuzzCaptureOpenFiles
FUZZ_ROOT_TARGETS := ./internal/executor:FuzzCaptureOpenFiles
FUZZ_ROOT_CMD ?=

fuzz: ## fuzz the executor's interface: operation decoder, request handling, connection, capture request and filter (FUZZTIME per target)
	@rc=0; for t in $(FUZZ_TARGETS); do \
	  pkg=$${t%%:*}; name=$${t##*:}; run=""; \
	  case " $(FUZZ_ROOT_TARGETS) " in *" $$t "*) run="$(FUZZ_ROOT_CMD)" ;; esac; \
	  echo "== $$pkg $$name ($(FUZZTIME)) $$run"; \
	  $$run $(GO) test -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME) $$pkg || rc=1; \
	done; exit $$rc

test-web: $(WEBDEPS)
	cd web && npm test

# The example suites of clients/examples (M18) against a gateway on the simulated kernel: pytest with the generated
# Python client and Jest with the generated TypeScript client, both also driving chaosctl. The Go test starts the
# gateway, builds chaosctl and runs the two suites; this target installs what they need.
EXAMPLES := clients/examples

test-examples: generate-web generate-python ## the example suites for pytest and Jest, against a simulated gateway
	$(VENV)/bin/pip install -q -r $(EXAMPLES)/pytest/requirements.txt clients/python/chaosgw-client
	cd $(EXAMPLES)/jest && npm ci --no-audit --no-fund && node_modules/.bin/tsc -p tsconfig.json
	EXAMPLES_PYTHON=$(CURDIR)/$(VENV)/bin/python EXAMPLES_PYTEST_DIR=$(CURDIR)/$(EXAMPLES)/pytest EXAMPLES_JEST_DIR=$(CURDIR)/$(EXAMPLES)/jest \
	  $(GO) test -tags examples -count=1 -timeout 15m -v -run TestTheExampleSuitesPassAgainstTheGateway ./internal/api

# The examples of the documentation (M30): the `sh run` blocks of the documents in internal/docscheck run against a gateway on the
# simulated kernel, with chaosctl built by the test, curl and jq; their printed output is compared with what the documents show.
# CHAOSGW_DOCS=docs/api-guide.md runs one document. The level 0 checks of the documents (the lint of the blocks, the schemas, the
# links) are part of `make test`.
test-docs: ## the examples of the user documentation, run against a simulated gateway (needs curl and jq)
	@command -v curl >/dev/null && command -v jq >/dev/null || { echo "test-docs needs curl and jq"; exit 1; }
	$(GO) test -tags examples -count=1 -timeout 15m -v -run TestTheDocumentationExamplesRunAgainstTheGateway ./internal/api

test-testbed: ## the namespace testbed: directly where possible, else in a VM
	$(GO) run ./tools/testvm run $(ARGS)

test-appliance: ## level 2: the gateway in a VM from the Ubuntu cloud images (needs root, QEMU, /dev/kvm, udhcpc and CHAOSGW_APPLIANCE_IMAGE_TAR)
	$(GO) test -tags appliance -count=1 -timeout 200m -v -run 'TestSmokeOnCleanUbuntuHosts|TestRecoveryAndStopOnCleanUbuntuHosts|TestContainerDeploymentOnCleanUbuntuHosts|TestInstallAndUninstallOnCleanUbuntuHosts' ./internal/appliance

test-appliance-upgrade: ## level 2: the update from a published release on both Ubuntu releases, one after the other (CHAOSGW_APPLIANCE_PREVIOUS_VERSION=1.0.0 and what test-appliance needs; the VM reaches github.com and ghcr.io)
	$(GO) test -tags appliance -count=1 -timeout 210m -v -run '^TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts$$' ./internal/appliance

test-vm: ## the namespace testbed in a QEMU VM (level 1b)
	$(GO) run ./tools/testvm run -mode vm $(ARGS)

vm-up: ## boot the persistent test VM (minutes once; then vm-test and vm-exec take seconds) — ARGS='-no-kvm ...'
	$(GO) run ./tools/testvm vm up $(ARGS)

vm-down: ## power the persistent test VM off
	$(GO) run ./tools/testvm vm down $(ARGS)

vm-status: ## state, kernel, uptime and queue of the persistent test VM
	$(GO) run ./tools/testvm vm status

vm-test: ## build testbed tests and run them in the persistent VM — ARGS='-run TestX ./internal/apply'
	$(GO) run ./tools/testvm vm run $(ARGS)

vm-exec: ## run a command in the persistent VM — CMD='nft list ruleset'
	@test -n "$(CMD)" || { echo "usage: make vm-exec CMD='command line'"; exit 2; }
	$(GO) run ./tools/testvm vm exec -- $(CMD)

test-privileged: ## the namespace testbed directly (level 1; needs privileges)
	$(GO) run ./tools/testvm run -mode direct $(ARGS)

# internal/api takes six to ten minutes under qemu-user on the CI runner (351 s to 585 s, then over 600 s in CI run 40412746566)
test-arm64: ## the unit tests as arm64 binaries under qemu-user
	GOARCH=arm64 CGO_ENABLED=0 $(GO) test -count=1 -timeout 30m -exec qemu-aarch64 ./...

# The preview server listens on E2E_PORT (default 4173); give each worktree its own port to run
# them side by side (`make test-e2e E2E_PORT=4174`). E2E_REUSE=1 reuses a server already running
# on the port instead of failing.
test-e2e: $(WEBDEPS) ## Playwright end-to-end tests (needs `npx playwright install chromium` once)
	cd web && npm run test:e2e

# ---- build ------------------------------------------------------------------------------------

# The tag webui embeds web/dist into chaosgw (package web); without it the binary serves the API only.
build: build-web ## build the web app into web/dist and chaosgw (with the app embedded) and chaosctl into bin/
	CGO_ENABLED=0 $(GO) build -tags webui -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

build-web: $(WEBDEPS)
	cd web && npm run build

dev: $(WEBDEPS) ## web dev server with a proxy to the API (CHAOSGW_API, default https://127.0.0.1:8443)
	cd web && npm run dev

image: ## multi-arch container image (no push)
	docker buildx build --platform linux/amd64,linux/arm64 -f deploy/Dockerfile \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t chaos-gateway:$(VERSION) .

image-local: ## container image for this machine's architecture, loaded as chaos-gateway:latest and :$(VERSION)
	docker buildx build --load -f deploy/Dockerfile \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
	  -t chaos-gateway:latest -t chaos-gateway:$(VERSION) .

clean: ## remove build output and generated, uncommitted code
	rm -rf bin web/dist web/src/api/generated clients/typescript/src clients/python/chaosgw-client clients/examples/jest/node_modules
