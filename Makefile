.DEFAULT_GOAL := all
SHELL := /bin/bash
.DELETE_ON_ERROR:
.PRECIOUS: build/%

# Ignore personal workspaces and never update dependencies during checks.
ifneq ($(MAKECMDGOALS),example-optional)
export GOWORK := off
endif
export GOFLAGS := $(GOFLAGS) -mod=readonly
GO ?= go
VERSION ?= v1.11.0
# Keep the comparison base independent of the candidate version.
BASE ?= v1.11.0
API_VERSION ?= $(VERSION)
API_PREFETCH ?= 0
API_SKIP_PIN_ONLY ?= 0
API_JOBS ?= 0
FASTRELEASE ?= fastrelease
FASTRELEASE_POLICY_PATH ?= tools/release-policy.json
FASTRELEASE_VERSION ?= auto
FASTRELEASE_REF ?= HEAD
FASTRELEASE_TIMEOUT ?= 25m
QUALIFY_MODE ?= source
DIST_DIR ?= dist
FR = "$(FASTRELEASE)"
FROZEN = --repo . --ref "$(FASTRELEASE_REF)" --policy-path "$(FASTRELEASE_POLICY_PATH)"
FASTRELEASE_TARGET ?=
FASTRELEASE_APIDIFF ?=
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0
MODULES ?=
TARGETS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64
EXTRA_TARGETS ?=
BINS := fastconfd fastconfctl fastconfgen
ALL_TARGETS := $(sort $(TARGETS) $(EXTRA_TARGETS))

.PHONY: all help build test test-jsonv2 test-all test-workspace test-candidate \
        vulnerabilities api-check lint fmt-check deps-check docs-check tools-check test-tools check tidy tidy-check \
        bench bench-guard cover example example-optional module-matrix soak \
        fastrelease-check fastrelease-plan fastrelease-status fastrelease-qualify fastrelease-matrix \
        fastrelease-docs fastrelease-imports fastrelease-notes fastrelease-artifacts \
        dist dist-clean dist-verify $(addprefix dist-,$(BINS)) FORCE

all: build test

help:
	@cat tools/README.md

build:
	go build ./...
	(cd cmd/fastconfgen && go build .)

test:
	go test -mod=readonly -race -count=1 -timeout=5m ./...

test-jsonv2:
	GOEXPERIMENT=jsonv2 go test -count=1 -timeout=5m ./...

test-all:
	python3 tools/fc.py modules test $(MODULES)

test-workspace:
	python3 tools/fc.py modules workspace $(MODULES)

test-candidate:
	VERSION=$(VERSION) python3 tools/fc.py candidate -- modules test $(MODULES)

vulnerabilities:
	python3 tools/fc.py vuln

api-check:
	@set -e; \
	if [ "$(BASE)" = "none" ]; then \
		echo "api-check: skipped (BASE=none establishes a new baseline)"; \
		exit 0; \
	fi; \
	if [ "$(origin BASE)" = file ] && [ "$(BASE)" = v1.11.0 ] && [ "$(API_VERSION)" = v1.11.0 ]; then \
		tag="$$(git tag --list v1.11.0)"; \
		if [ -z "$$tag" ]; then \
			echo "api-check: skipped comparison while establishing v1.11.0 (breaking API changes since v1.10.0)"; \
			exit 0; \
		fi; \
	fi; \
	if [ "$(API_PREFETCH)" = "1" ]; then \
		GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" prefetch --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" \
			--base "$(BASE)" $(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)",--target all) --network --go "$(GO)"; \
	fi; \
	GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" api-check --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" \
		--base "$(BASE)" --version "$(API_VERSION)" \
		$(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)") \
		$(if $(filter-out 0,$(API_JOBS)),--jobs "$(API_JOBS)") \
		$(if $(filter 1,$(API_SKIP_PIN_ONLY)),--skip-pin-only) \
		$(if $(FASTRELEASE_APIDIFF),--apidiff "$(FASTRELEASE_APIDIFF)",--tool-network) \
		--trust-source --go "$(GO)"

lint:
	VERSION=$(VERSION) python3 tools/fc.py candidate -- modules lint $(MODULES) -- $(GOLANGCI_LINT)

fmt-check:
	python3 tools/fc.py repo fmt $(GOLANGCI_LINT)

deps-check:
	python3 tools/fc.py repo deps

docs-check:
	python3 -B tools/doc_links.py

tools-check:
	python3 -B -c 'import pathlib; [compile(p.read_bytes(), str(p), "exec") for p in pathlib.Path("tools").glob("**/*.py")]'
	actionlint

test-tools:
	python3 -B -m unittest discover -s tools/tests -v

check: fmt-check deps-check docs-check tidy-check test-tools

tidy:
	VERSION=$(VERSION) python3 tools/fc.py modules tidy $(MODULES)

tidy-check:
	VERSION=$(VERSION) python3 tools/fc.py modules tidy-check $(MODULES)

bench:
	go test -run '^$$' -bench . -benchmem ./...

bench-guard:
	python3 tools/fc.py bench-guard

cover:
	go test -race -count=1 -timeout=5m -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

example:
	go test -count=1 -run '^Example' ./...
	go test -count=1 ./examples/...
	go run ./examples/fs
	go run ./examples/cloud-reload
	python3 tools/fc.py modules exec $(MAKE) example-optional

# Called inside one disposable workspace by example.
example-optional:
	go -C integrations/cli/pflag run ../../../examples/pflag/main.go
	go -C providers/s3 run ../../examples/s3/main.go
	go -C providers/parameterstore run ../../examples/parameterstore/main.go
	go -C providers/gcs run ../../examples/gcs/main.go
	go -C providers/azblob run ../../examples/azblob/main.go
	go -C providers/appconfig run ../../examples/appconfig/main.go
	go -C providers/azappconfig run ../../examples/azappconfig/main.go
	go -C providers/azappconfig test ../../examples/azappconfig/main.go ../../examples/azappconfig/main_test.go
	go -C secrets/age run ../../examples/age/main.go
	go -C secrets/age test ../../examples/age/main.go ../../examples/age/main_test.go
	go -C providers/secretmanager run ../../examples/secretmanager/main.go
	go -C integrations/notify/sns run ../../../examples/sns/main.go
	go -C integrations/notify/azservicebus run ../../../examples/azservicebus/main.go
	go -C integrations/notify/pubsub run ../../../examples/pubsub/main.go

soak:
	FASTCONF_SOAK_DURATION=$${FASTCONF_SOAK_DURATION:-10s} go test -race -count=1 -timeout=10m -run '^TestResourceSoak$$' -v ./tests/soak

module-matrix:
	@GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" modules --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)"

# Read-only release gates via fastrelease (reads committed policy via --policy-path).
fastrelease-check:
	@GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" check --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" \
		$(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)") \
		$(if $(filter 1,$(PUBLISHED)),--published --version "$(VERSION)",$(if $(filter 1,$(RELEASE_CHECK)),--strict --version "$(FASTRELEASE_VERSION)"))

fastrelease-plan:
	@GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" plan --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" \
		--version "$(FASTRELEASE_VERSION)" $(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)")

fastrelease-status:
	@GOWORK=off GOTOOLCHAIN=local "$(FASTRELEASE)" status --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" \
		--version "$(FASTRELEASE_VERSION)" $(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)")

# Source rehearsals may use a prospective version. Formal candidates must not
# already be tagged; published qualification reads the exact tags, never HEAD.
fastrelease-qualify:
	@set -eu; case "$(QUALIFY_MODE)" in \
	  source) set -- --source-mode --ref "$(FASTRELEASE_REF)" ;; \
	  candidate) set -- --ref "$(FASTRELEASE_REF)" ;; \
	  published) set -- --published ;; \
	  *) echo 'QUALIFY_MODE must be source, candidate or published' >&2; exit 2 ;; \
	esac; \
	if [ "$(QUALIFY_MODE)" != source ] && [ "$(FASTRELEASE_VERSION)" = auto ]; then \
	  echo 'Specify an exact FASTRELEASE_VERSION for candidate/published qualification' >&2; exit 2; \
	fi; \
	GOWORK=off GOTOOLCHAIN=local $(FR) qualify --repo . --policy-path "$(FASTRELEASE_POLICY_PATH)" "$$@" \
	  --version "$(FASTRELEASE_VERSION)" $(if $(FASTRELEASE_TARGET),--target "$(FASTRELEASE_TARGET)",--match-go) \
	  --network --trust-fixtures --go "$(GO)" --timeout "$(FASTRELEASE_TIMEOUT)"

fastrelease-matrix:
	@$(FR) modules $(FROZEN) --format github-matrix

fastrelease-imports:
	@$(FR) check imports $(FROZEN)

fastrelease-docs:
	@$(FR) docs check $(FROZEN) --version "$(VERSION)"

fastrelease-notes:
	@$(FR) notes extract $(FROZEN) --version "$(VERSION)" --component all

# The canonical release matrix rejects additional files. Keep dist-verify for
# developer-selected TARGETS/EXTRA_TARGETS, not for qualifying a release.
fastrelease-artifacts:
	@$(FR) artifacts verify $(FROZEN) --version "$(VERSION)" --dist-dir "$(DIST_DIR)"

# FORCE prevents a source or VERSION change from reusing stale binaries.
build/%: FORCE
	VERSION=$(VERSION) python3 tools/fc.py dist build $*

dist/%: build/%
	VERSION=$(VERSION) python3 tools/fc.py dist archive $*

define DIST_BIN_template
dist-$(1): $$(foreach t,$$(ALL_TARGETS),dist/$(1)-$$(subst /,-,$$(t)))
endef
$(foreach b,$(BINS),$(eval $(call DIST_BIN_template,$(b))))

dist: $(addprefix dist-,$(BINS))
	VERSION=$(VERSION) python3 tools/fc.py dist checksums $(foreach b,$(BINS),$(foreach t,$(ALL_TARGETS),$(b)-$(subst /,-,$(t))))

dist-verify:
	python3 tools/fc.py dist verify

dist-clean:
	rm -rf build dist
