# ResMan Makefile
# Author: Francesco Defilippo <francesco@defilippo.org>
# License: GPLv3

# ============================================================================
# CONFIGURABLE VARIABLES
# ============================================================================

# Project name
PROJECT_NAME = resman
REPORT_NAME = resman-report
VERSION = 1.44.1
RELEASE = 1
PROJECT_ROOT := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))

# Paths
GO = go
GOLANGCI_LINT = golangci-lint
GOLANGCI_LINT_VERSION = v2.14.0
GOVULNCHECK ?= $(shell command -v govulncheck 2>/dev/null || { if [ -x "$$HOME/go/bin/govulncheck" ]; then printf '%s\n' "$$HOME/go/bin/govulncheck"; fi; })
GOVULNCHECK_VERSION = v1.8.0
GORELEASER = goreleaser
SHELLCHECK = shellcheck

# Build directories
BUILD_DIR = build
DIST_DIR = dist
DEPS_REPORT_DIR ?= $(BUILD_DIR)/dependencies
RPMBUILD_DIR = $(HOME)/rpmbuild
RPM = rpm
RPMBUILD = rpmbuild
DEB_BUILD_DIR = $(BUILD_DIR)/deb
BIN_DIR = /usr/bin
CONF_DIR = /etc/resman
STATE_DIR = /var/lib/resman
SYSTEMD_DIR = /usr/lib/systemd/system

# Go parameters
# CGO is required for user name resolution via NSS (LDAP, NIS, SSSD support)
CGO_ENABLED = 1
export CGO_ENABLED

GO_FLAGS = -v
GO_LDFLAGS = -ldflags="-s -w -X 'main.version=$(VERSION)-$(RELEASE)'"
GO_TAGS =
VULN_PACKAGES ?= ./...
DEPS_CORE_MODULES = \
	github.com/cilium/ebpf \
	github.com/coreos/go-systemd/v22 \
	github.com/fsnotify/fsnotify \
	github.com/go-echarts/go-echarts/v2 \
	github.com/godbus/dbus/v5 \
	github.com/golang-jwt/jwt/v5 \
	github.com/mattn/go-sqlite3 \
	github.com/modelcontextprotocol/go-sdk \
	github.com/msteinert/pam/v2 \
	github.com/prometheus/client_golang \
	github.com/shirou/gopsutil/v3 \
	github.com/tklauser/go-sysconf \
	golang.org/x/sys \
	gopkg.in/yaml.v3

# CGO compiler settings
export CC = gcc
export CGO_CFLAGS = -O2
export CGO_LDFLAGS = -lresolv

# Supported architectures
ARCHES = amd64 arm64
OSES = linux

# Debian packaging (native CGO build)
DEB_ARCH ?= $(shell dpkg --print-architecture 2>/dev/null)
DEB_PACKAGE_VERSION = $(VERSION)-$(RELEASE)
DEB_PACKAGE_DIR = $(DEB_BUILD_DIR)/$(PROJECT_NAME)_$(DEB_PACKAGE_VERSION)_$(DEB_ARCH)
DEB_PACKAGE_FILE = $(DEB_BUILD_DIR)/$(PROJECT_NAME)_$(DEB_PACKAGE_VERSION)_$(DEB_ARCH).deb
DEB_BINARY = $(DEB_BUILD_DIR)/$(PROJECT_NAME)
DEB_REPORT_PACKAGE_DIR = $(DEB_BUILD_DIR)/$(REPORT_NAME)_$(DEB_PACKAGE_VERSION)_$(DEB_ARCH)
DEB_REPORT_PACKAGE_FILE = $(DEB_REPORT_PACKAGE_DIR).deb
DEB_REPORT_BINARY = $(DEB_BUILD_DIR)/$(REPORT_NAME)
DEB_SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct)
DEB_CGO_CFLAGS = $(CGO_CFLAGS) -D_FORTIFY_SOURCE=2 -fstack-protector-strong -fPIE
DEB_GO_FLAGS = -buildmode=pie
DEB_LINK_FLAGS = -s -w -linkmode=external -extldflags=-Wl,-z,relro,-z,now
DEB_GO_LDFLAGS = -ldflags="$(DEB_LINK_FLAGS) -X 'main.version=$(VERSION)-$(RELEASE)'"

# ============================================================================
# PRIMARY TARGETS
# ============================================================================

.PHONY: all build build-report clean test test-sendmail test-control-cycle-log-summary fuzz test-functional-smolvm-missing-io-startup test-functional-smolvm-mcp-filter-reload test-functional-smolvm-psi-refresh test-functional-smolvm-preflight \
	test-functional-smolvm-unit test-functional-real-kernel-unit test-functional-real-kernel-psi test-functional-real-kernel-block-io test-functional-real-kernel-cpu-points test-functional-final test-functional-final-unit ci-quality ci-test verify-format verify-modules verify-promtool verify-shellcheck verify-contracts lint lint-required lint-install install uninstall rpm deb container-build container-run help

.PHONY: test-functional-systemd239-unit test-functional-systemd239-qemu test-functional-io-device-weight-unit test-functional-io-device-weight-qemu test-functional-io-device-weight-attribution-qemu
.PHONY: test-functional-cpu-delegation-unit test-functional-cpu-delegation-qemu
.PHONY: test-functional-early-boot-unit test-functional-early-boot-qemu
.PHONY: test-functional-node-report-unit test-functional-node-report-guests

.PHONY: prepare-go-worktree deps-check deps-check-json deps-verify deps-vuln deps-vuln-install deps-audit deps-weekly deps-report deps-test deps-update deps-update-core

all: clean test lint build

# ============================================================================
# DEVELOPMENT AND BUILD
# ============================================================================

# Local development build
build: deps
	@echo "Building $(PROJECT_NAME)..."
	$(GO) build $(GO_FLAGS) $(GO_LDFLAGS) $(GO_TAGS) -o $(PROJECT_NAME)
	@echo "Build completed: ./$(PROJECT_NAME)"

# Optional node report; needs the PAM headers (libpam0g-dev or pam-devel). The PAM
# binding uses RTLD_NEXT, which glibc on EL8 and EL9 declares only for _GNU_SOURCE.
build-report: deps
	@echo "Building $(REPORT_NAME)..."
	CGO_CFLAGS="$(CGO_CFLAGS) -D_GNU_SOURCE" $(GO) build $(GO_FLAGS) -ldflags="-s -w" $(GO_TAGS) -o $(REPORT_NAME) ./cmd/$(REPORT_NAME)
	@echo "Build completed: ./$(REPORT_NAME)"

# Multi-architecture release build
release: deps test lint
	@echo "Building release binaries for multiple architectures..."
	@mkdir -p $(BUILD_DIR)
	@for os in $(OSES); do \
		for arch in $(ARCHES); do \
			echo "Building for $$os/$$arch..."; \
			GOOS=$$os GOARCH=$$arch $(GO) build $(GO_FLAGS) $(GO_LDFLAGS) $(GO_TAGS) \
			-o $(BUILD_DIR)/$(PROJECT_NAME)-$(VERSION)-$$os-$$arch; \
		done \
	done
	@echo "Release binaries are available in: $(BUILD_DIR)/"

# Static build without C dependencies
static: deps
	@echo "Building static binary..."
	CGO_ENABLED=0 $(GO) build $(GO_FLAGS) $(GO_LDFLAGS) -a -installsuffix cgo -o $(PROJECT_NAME)-static
	@echo "Static binary build completed: ./$(PROJECT_NAME)-static"

# ============================================================================
# TESTS AND QUALITY
# ============================================================================

# Run the authoritative quality-gate sequence used by pull requests and releases.
ci-quality: verify-modules verify-format verify-promtool verify-shellcheck
	@echo "Running CI quality gates..."
	$(GO) build ./...
	$(GO) vet ./...
	$(MAKE) test-control-cycle-log-summary
	$(MAKE) verify-contracts GO="$(GO)"
	$(MAKE) test-functional-final-unit
	$(MAKE) test-functional-real-kernel-unit
	$(MAKE) test-functional-systemd239-unit
	$(MAKE) test-functional-io-device-weight-unit
	$(MAKE) test-functional-cpu-delegation-unit
	$(MAKE) test-functional-early-boot-unit
	$(MAKE) test-functional-node-report-unit
	$(MAKE) ci-test GO="$(GO)"
	$(MAKE) lint-required GO="$(GO)"

# Run the race-enabled test command shared by CI and its mutation tests.
ci-test: prepare-go-worktree
	$(GO) test -race -cover ./...

# Fail when any tracked Go source is not gofmt-clean.
verify-format:
	@set -eu; \
	unformatted="$$(git ls-files -z -- '*.go' | xargs -0 -r sh -c 'for file do [ ! -f "$$file" ] || gofmt -l "$$file"; done' sh)"; \
	if [ -n "$$unformatted" ]; then \
		echo "The following Go files are not formatted:" >&2; \
		echo "$$unformatted" >&2; \
		exit 1; \
	fi

# Verify dependencies and reject go.mod or go.sum changes produced by tidy.
verify-modules: deps
	git diff --exit-code -- go.mod go.sum

# CI installs promtool deliberately, so its absence must fail rather than warn.
verify-promtool:
	@command -v promtool >/dev/null 2>&1 || { \
		echo "promtool is required by ci-quality but was not found" >&2; \
		exit 1; \
	}

# Check every tracked shell script. CI sets REQUIRE_SHELLCHECK=1 so a missing
# binary cannot silently disable the gate; local runs retain a visible warning.
verify-shellcheck:
	@SHELLCHECK="$(SHELLCHECK)" REQUIRE_SHELLCHECK="$(REQUIRE_SHELLCHECK)" $(PROJECT_ROOT)scripts/verify-shellcheck.sh

# Run unit tests.
test: deps
	@echo "Running tests..."
	$(GO) test -v -cover ./...

# Exercise the sendmail helper with deterministic external commands.
test-sendmail: prepare-go-worktree
	GO="$(GO)" scripts/sendmail_test.sh

# Exercise the control-cycle log analyzer with plain and compressed rotations.
test-control-cycle-log-summary:
	scripts/analyze-control-cycles_test.sh

# Run tests with coverage.
test-cover: deps
	@echo "Running tests with coverage..."
	$(GO) test -v -coverprofile=coverage.out ./...
	$(GO) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

# Verify fail-closed startup when io is named but io.max is unavailable.
test-functional-smolvm-missing-io-startup:
	SMOLVM_SCENARIO=missing-io-startup test/functional/smolvm/run.sh run

# Verify acknowledged MCP filter persistence and runtime publication.
test-functional-smolvm-mcp-filter-reload:
	SMOLVM_SCENARIO=mcp-filter-reload test/functional/smolvm/run.sh run

# Verify PSI observation refresh neutrality, or return BLOCKED when PSI is absent.
test-functional-smolvm-psi-refresh:
	SMOLVM_SCENARIO=psi-refresh-neutrality SMOLVM_REQUIRE_PSI=1 test/functional/smolvm/run.sh run

# Check host SmolVM/KVM prerequisites without building or starting a guest.
test-functional-smolvm-preflight:
	test/functional/smolvm/run.sh preflight

# Exercise the host-side harness contract without requiring KVM.
test-functional-smolvm-unit:
	test/functional/smolvm/host_test.sh

# Exercise packaged-service harness sequencing without a remote host.
test-functional-real-kernel-unit:
	test/functional/real-kernel/host_test.sh

# Exercise the EL8/systemd 239 QEMU harness without starting a VM.
test-functional-systemd239-unit:
	test/functional/systemd239/qemu_test.sh

# Qualify an exact EL8 RPM inside a disposable QEMU guest on terra.
test-functional-systemd239-qemu:
	test/functional/systemd239/remote-qemu.sh "$(RESMAN_EL8_QEMU_HOST)" "$(RESMAN_EL8_RPM)" "$(RESMAN_EL8_RPM_MANIFEST)"

# Exercise the EL8 cpu-delegation reproduction harness without starting a VM.
test-functional-cpu-delegation-unit:
	test/functional/cpu-delegation/host_test.sh

# Reproduce the EL8 cpu-delegation refusal inside a disposable QEMU guest.
test-functional-cpu-delegation-qemu:
	test/functional/cpu-delegation/remote-qemu.sh "$(RESMAN_CPUDEL_QEMU_HOST)" "$(RESMAN_EL8_RPM)" "$(RESMAN_EL8_RPM_MANIFEST)"

# Exercise the early-boot qualification harness without starting a VM.
test-functional-early-boot-unit:
	test/functional/early-boot/host_test.sh

# Qualify the early-boot start on one EL platform (el8, el9 or el10) in QEMU.
test-functional-early-boot-qemu:
	test/functional/early-boot/remote-qemu.sh "$(RESMAN_EBOOT_QEMU_HOST)" "$(RESMAN_EBOOT_PLATFORM)" "$(RESMAN_EBOOT_RPM)" "$(RESMAN_EBOOT_RPM_MANIFEST)"

# Test the node report harness without a host or a container.
test-functional-node-report-unit:
	test/functional/node-report/host_test.sh

# Qualify the packaged node report in disposable systemd guests on RESMAN_REPORT_GUEST_HOST.
test-functional-node-report-guests:
	test/functional/node-report/run.sh run "$(RESMAN_REPORT_GUEST_HOST)" "$(RESMAN_REPORT_PACKAGES)" "$(RESMAN_REPORT_PREVIOUS_PACKAGES)"

# Exercise the IODeviceWeight platform-characterization harness without KVM.
test-functional-io-device-weight-unit:
	test/functional/io-device-weight/host_test.sh

# Characterize IODeviceWeight on the pinned EL8, EL9, and EL10 QEMU matrix.
test-functional-io-device-weight-qemu:
	test/functional/io-device-weight/remote-qemu.sh "$(RESMAN_IODEVICEWEIGHT_QEMU_HOST)"

test-functional-io-device-weight-attribution-qemu:
	test/functional/io-device-weight/remote-qemu.sh "$(RESMAN_IODEVICEWEIGHT_QEMU_HOST)" io-device-weight-ol8-uek-attribution

# Exercise the packaged-daemon weighted-I/O effect harness without KVM.
test-functional-io-device-weight-effect-unit:
	test/functional/io-device-weight-effect/host_test.sh

# Qualify BFQ and io.cost delivery on the exact OL9/RHCK representative.
test-functional-io-device-weight-effect-qemu:
	test/functional/io-device-weight-effect/remote-qemu.sh "$(RESMAN_IO_EFFECT_QEMU_HOST)" "$(RESMAN_EL9_RPM)" "$(RESMAN_EL9_RPM_MANIFEST)"

# Run current-revision evidence on an explicitly selected disposable real-kernel host.
test-functional-real-kernel-psi:
	test/functional/real-kernel/remote.sh psi-refresh-neutrality "$(RESMAN_REAL_KERNEL_HOST)"

test-functional-real-kernel-block-io:
	test/functional/real-kernel/remote.sh block-io-all-dimensions "$(RESMAN_REAL_KERNEL_HOST)"

test-functional-real-kernel-cpu-points:
	test/functional/real-kernel/remote.sh cpu-points-proportional "$(RESMAN_REAL_KERNEL_HOST)"

# Compose focused tests, SmolVM scenarios, and capability-specific real-kernel evidence.
test-functional-final:
	test/functional/final/run.sh

# Prove that the final gate cannot turn missing or failed required rows into PASS.
test-functional-final-unit:
	test/functional/final/gate_test.sh

# Verify mechanically checkable development-guide contracts.
verify-contracts: prepare-go-worktree
	@echo "Verifying architectural contracts..."
	$(GO) run ./scripts/generate-config-reference --check
	$(GO) test -count=1 ./config -run '^(TestEveryEnvironmentFieldUsesAValidatedHandler|TestLoadFromFileRejectsUnknownKeyWithPath|TestPublicConfigReferenceMatchesRuntimeContract|TestExampleConfigMatchesRuntimeDefaults|TestEmptyIncludeListMeaningsMatchEligibility|TestSecondaryConfigurationReferencesStayFocusedAndSecure)$$'
	$(MAKE) test-sendmail
	$(GO) run ./scripts/verify-contracts

# Fuzz the parsing and protocol boundaries for a bounded time. Go fuzzes one
# target per invocation, so each is driven in turn; FUZZTIME sets the budget per
# target. The seed corpora live in the targets themselves and run under `make
# test`, so this gate adds generated inputs on top of the committed ones.
FUZZTIME ?= 30s
FUZZ_TARGETS = \
	./config:FuzzLoadAndValidate \
	./config:FuzzParseByteQuota \
	./cgroup:FuzzReadIOStatsFile \
	./mcp:FuzzMCPHTTPHandler

fuzz: deps
	@set -eu; \
	for target in $(FUZZ_TARGETS); do \
		pkg="$${target%%:*}"; \
		name="$${target##*:}"; \
		echo "Fuzzing $$name in $$pkg for $(FUZZTIME)..."; \
		$(GO) test "$$pkg" -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME); \
	done

# Lint the code. The unlimited issue flags disable golangci-lint's default
# deduplication, which would otherwise hide repeated findings after the first three.
lint: deps
	@echo "Running linters..."
	@if command -v $(GOLANGCI_LINT) >/dev/null 2>&1; then \
		$(GOLANGCI_LINT) run --max-same-issues=0 --max-issues-per-linter=0 ./...; \
	else \
		echo "golangci-lint is not installed (run 'make lint-install'); running go vet instead..."; \
		$(GO) vet ./...; \
	fi

# The authoritative gate requires a linter binary; CI passes its pinned binary explicitly.
lint-required: deps
	@command -v $(GOLANGCI_LINT) >/dev/null 2>&1 || { \
		echo "$(GOLANGCI_LINT) is required by ci-quality but was not found" >&2; \
		exit 1; \
	}
	$(GOLANGCI_LINT) run --max-same-issues=0 --max-issues-per-linter=0 ./...

# Install the pinned golangci-lint version in $(GOPATH)/bin.
lint-install: prepare-go-worktree
	@echo "Installing golangci-lint $(GOLANGCI_LINT_VERSION)..."
	$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	@echo "golangci-lint installed in $$($(GO) env GOPATH)/bin"

# Format the code.
fmt: prepare-go-worktree
	@echo "Formatting code..."
	$(GO) fmt ./...

# Refuse repository-local Go caches and keep generated build content outside the
# main module package walk.
prepare-go-worktree:
	@GO="$(GO)" PROJECT_ROOT="$(PROJECT_ROOT)" $(PROJECT_ROOT)scripts/prepare-go-worktree.sh

# Verify dependencies.
deps: prepare-go-worktree
	@echo "Checking/updating dependencies..."
	$(GO) mod tidy
	$(GO) mod verify

# List available module updates without changing go.mod or go.sum.
deps-check: prepare-go-worktree
	$(GO) list -u -m all

# Emit available module updates as a stream of JSON objects.
deps-check-json: prepare-go-worktree
	@$(GO) list -u -m -json all

# Verify downloaded module contents against their recorded checksums.
deps-verify: prepare-go-worktree
	$(GO) mod verify

# Scan reachable symbols with the official Go vulnerability scanner.
deps-vuln: prepare-go-worktree
	@if [ -z "$(GOVULNCHECK)" ]; then \
		echo "govulncheck is not installed; run 'make deps-vuln-install' first" >&2; \
		exit 127; \
	fi
	@scanner_version="$$("$(GOVULNCHECK)" -version | sed -n 's/^Scanner: govulncheck@//p')"; \
	if [ "$$scanner_version" != "$(GOVULNCHECK_VERSION)" ]; then \
		echo "govulncheck $$scanner_version is installed; version $(GOVULNCHECK_VERSION) is required" >&2; \
		echo "run 'make deps-vuln-install'" >&2; \
		exit 127; \
	fi
	"$(GOVULNCHECK)" $(VULN_PACKAGES)

# Install the reviewed scanner version through the selected Go toolchain.
deps-vuln-install: prepare-go-worktree
	$(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

# Run the non-mutating checks and fail on reachable vulnerabilities.
deps-audit: deps-check deps-verify deps-vuln

# Produce the periodic report and its raw inputs.
deps-weekly: deps-report

deps-report: prepare-go-worktree
	GO="$(GO)" GOVULNCHECK="$(GOVULNCHECK)" GOVULNCHECK_VERSION="$(GOVULNCHECK_VERSION)" VULN_PACKAGES="$(VULN_PACKAGES)" OUTDIR="$(DEPS_REPORT_DIR)" $(PROJECT_ROOT)scripts/deps-report.sh

# Run the normal quality gate and bounded fuzzing after an intentional update.
deps-test:
	$(MAKE) ci-quality GO="$(GO)"
	$(MAKE) fuzz GO="$(GO)"

# Update exactly one named module from a clean module-file baseline.
deps-update: prepare-go-worktree
	@test -n "$(MODULE)" || { echo "Set MODULE, for example: make deps-update MODULE=golang.org/x/sys" >&2; exit 2; }
	@test "$(words $(MODULE))" -eq 1 || { echo "MODULE must name exactly one module" >&2; exit 2; }
	@test -z "$$(git status --porcelain -- go.mod go.sum)" || { echo "go.mod or go.sum already has uncommitted changes" >&2; exit 2; }
	$(GO) get -u "$(MODULE)"
	$(GO) mod tidy
	$(GO) mod verify

# Update the explicit direct dependency set from a clean module-file baseline.
deps-update-core: prepare-go-worktree
	@test -z "$$(git status --porcelain -- go.mod go.sum)" || { echo "go.mod or go.sum already has uncommitted changes" >&2; exit 2; }
	$(GO) get -u $(DEPS_CORE_MODULES)
	$(GO) mod tidy
	$(GO) mod verify

# ============================================================================
# INSTALLATION
# ============================================================================

# Install locally; this requires elevated permissions.
install: build
	@echo "Installing $(PROJECT_NAME) to $(BIN_DIR)..."
	sudo install -m 755 $(PROJECT_NAME) $(BIN_DIR)/
	sudo install -d -m 0700 $(CONF_DIR) $(STATE_DIR)
	@if sudo test -e $(CONF_DIR)/resman.conf || sudo test -L $(CONF_DIR)/resman.conf; then \
		echo "Preserving existing $(CONF_DIR)/resman.conf"; \
	else \
		sudo install -m 0600 config/resman.conf.example $(CONF_DIR)/resman.conf; \
	fi
	@if sudo test -e $(CONF_DIR)/cpu-points.map || sudo test -L $(CONF_DIR)/cpu-points.map; then \
		echo "Preserving existing $(CONF_DIR)/cpu-points.map"; \
	else \
		sudo install -m 0600 config/cpu-points.map.example $(CONF_DIR)/cpu-points.map; \
	fi
	@if sudo test -e $(CONF_DIR)/io-weights.map || sudo test -L $(CONF_DIR)/io-weights.map; then \
		echo "Preserving existing $(CONF_DIR)/io-weights.map"; \
	else \
		sudo install -m 0600 config/io-weights.map.example $(CONF_DIR)/io-weights.map; \
	fi
	sudo install -m 644 packaging/systemd/resman.service $(SYSTEMD_DIR)/
	sudo install -d -m 0755 /usr/share/doc/resman
	sudo install -m 0644 docs/PREFLIGHT.md docs/BLOCK-IOPS-SOURCE-DESIGN.md docs/IO-LIMITS.md docs/UPGRADING.md docs/CONFIGURATION.md docs/CPU-POINTS-OBSERVABILITY.md docs/IO-WEIGHTS.md docs/SYSTEMD-PROPERTY-LEASES.md /usr/share/doc/resman/
	sudo install -m 0644 docs/PRESSURE.md docs/METRICS-ROLLUPS.md docs/PROCESS-ACTIVITY.md /usr/share/doc/resman/
	sudo systemctl daemon-reload
	@echo "Installation completed!"
	@echo "Configuration: $(CONF_DIR)/resman.conf"
	@echo "Service: $(SYSTEMD_DIR)/resman.service"

# Uninstall ResMan.
uninstall:
	@echo "Uninstalling $(PROJECT_NAME)..."
	sudo rm -f $(BIN_DIR)/$(PROJECT_NAME)
	sudo rm -f $(CONF_DIR)/resman.conf
	sudo rm -f $(CONF_DIR)/cpu-points.map
	sudo rm -f $(CONF_DIR)/io-weights.map
	sudo rm -f $(SYSTEMD_DIR)/resman.service
	sudo systemctl daemon-reload
	@echo "Uninstallation completed!"

# ============================================================================
# RPM PACKAGING
# ============================================================================

# Refuse to create an artifact when the build host cannot expand the systemd
# macros that become package scriptlets.
rpm-check:
	@command -v $(RPM) >/dev/null 2>&1 || { echo "rpm is required"; exit 1; }
	@command -v $(RPMBUILD) >/dev/null 2>&1 || { echo "rpmbuild is required"; exit 1; }
	@unitdir="$$($(RPM) --eval '%{_unitdir}')"; \
	case "$$unitdir" in /*) ;; *) echo "rpm _unitdir is unresolved: $$unitdir"; exit 1 ;; esac
	@for macro in systemd_post systemd_preun systemd_postun_with_restart; do \
		expansion="$$($(RPM) --eval "%$${macro} resman.service")"; \
		case "$$expansion" in ""|*"%$${macro}"*) \
			echo "rpm macro %$${macro} is unavailable; install systemd-rpm-macros"; exit 1 ;; \
		esac; \
	done

# Create the RPM build structure.
rpm-dirs:
	@echo "Creating RPM build directories..."
	mkdir -p \
		$(RPMBUILD_DIR)/BUILD \
		$(RPMBUILD_DIR)/RPMS \
		$(RPMBUILD_DIR)/SOURCES \
		$(RPMBUILD_DIR)/SPECS \
		$(RPMBUILD_DIR)/SRPMS

# Create the RPM source tarball.
rpm-source: rpm-check build rpm-dirs
	@echo "Creating source tarball for RPM..."
	mkdir -p $(PROJECT_NAME)-$(VERSION)
	cp -r *.go go.mod go.sum \
		cmd/ config/ cgroup/ metrics/ state/ logging/ reloader/ mcp/ database/ internal/ \
		README.md LICENSE \
		packaging/ docs/ \
		$(PROJECT_NAME)-$(VERSION)/
	mkdir -p $(PROJECT_NAME)-$(VERSION)/scripts
	cp scripts/sendmail.sh scripts/resman-sendmail-hook.sh scripts/prepare-go-worktree.sh $(PROJECT_NAME)-$(VERSION)/scripts/
	mkdir -p $(PROJECT_NAME)-$(VERSION)/packaging/syslog
	cp packaging/syslog/resman.conf $(PROJECT_NAME)-$(VERSION)/packaging/syslog/ 2>/dev/null || true
	cp packaging/syslog/resman $(PROJECT_NAME)-$(VERSION)/packaging/syslog/ 2>/dev/null || true
	tar czf $(RPMBUILD_DIR)/SOURCES/$(PROJECT_NAME)-$(VERSION).tar.gz $(PROJECT_NAME)-$(VERSION)
	rm -rf $(PROJECT_NAME)-$(VERSION)
	@echo "Source tarball created: $(RPMBUILD_DIR)/SOURCES/$(PROJECT_NAME)-$(VERSION).tar.gz"

# Build RPM
rpm: rpm-source
	@echo "Building RPM package..."
	cp packaging/rpm/$(PROJECT_NAME).spec $(RPMBUILD_DIR)/SPECS/
	$(RPMBUILD) --define "_topdir $(RPMBUILD_DIR)" -ba $(RPMBUILD_DIR)/SPECS/$(PROJECT_NAME).spec
	@for name in $(PROJECT_NAME) $(REPORT_NAME); do \
		set -- $(RPMBUILD_DIR)/RPMS/*/$$name-$(VERSION)-$(RELEASE).*.rpm; \
		[ "$$#" -eq 1 ] && [ -f "$$1" ] || { echo "RPM build did not produce exactly one $$name package"; exit 1; }; \
		scripts="$$($(RPM) -qp --scripts "$$1")" || exit 1; \
		case "$$scripts" in *'%systemd_'*) echo "$$name RPM contains an unresolved systemd scriptlet macro"; exit 1 ;; esac; \
		echo "RPM created: $$1"; \
	done

# Install the RPM locally.
rpm-install: rpm
	@echo "Installing RPM..."
	sudo rpm -ivh --force $(RPMBUILD_DIR)/RPMS/*/$(PROJECT_NAME)-$(VERSION)-$(RELEASE).*.rpm

# ============================================================================
# DEBIAN PACKAGING
# ============================================================================

# Validate tools and architecture for a native CGO build
deb-check:
	@command -v dpkg >/dev/null 2>&1 || { echo "dpkg is required"; exit 1; }
	@command -v dpkg-deb >/dev/null 2>&1 || { echo "dpkg-deb is required"; exit 1; }
	@command -v dpkg-shlibdeps >/dev/null 2>&1 || { echo "dpkg-dev is required"; exit 1; }
	@test -n "$(DEB_ARCH)" || { echo "unable to determine Debian architecture"; exit 1; }
	@case "$(DEB_ARCH):$$($(GO) env GOARCH)" in \
		amd64:amd64|arm64:arm64) ;; \
		*) echo "unsupported native Debian/Go architecture pair: $(DEB_ARCH):$$($(GO) env GOARCH)"; exit 1 ;; \
	esac

# Create the Debian build directory
deb-dirs:
	@echo "Creating Debian build directory..."
	mkdir -p $(DEB_BUILD_DIR)

# Build the native Debian/Ubuntu binary with CGO/NSS support
deb-binary: deps deb-check deb-dirs
	@echo "Building native Debian binary for $(DEB_ARCH)..."
	CGO_CFLAGS="$(DEB_CGO_CFLAGS)" \
		$(GO) build $(GO_FLAGS) $(DEB_GO_FLAGS) $(DEB_GO_LDFLAGS) $(GO_TAGS) -o $(DEB_BINARY)

# Build the optional node report for Debian/Ubuntu; see build-report.
deb-report-binary: deps deb-check deb-dirs
	@echo "Building native Debian $(REPORT_NAME) binary for $(DEB_ARCH)..."
	CGO_CFLAGS="$(DEB_CGO_CFLAGS) -D_GNU_SOURCE" \
		$(GO) build $(GO_FLAGS) $(DEB_GO_FLAGS) -ldflags="$(DEB_LINK_FLAGS)" $(GO_TAGS) -o $(DEB_REPORT_BINARY) ./cmd/$(REPORT_NAME)

# Prepare the Debian package structures and metadata
deb-prepare: deb-binary deb-report-binary
	@echo "Preparing Debian package structures..."
	SOURCE_DATE_EPOCH=$(DEB_SOURCE_DATE_EPOCH) packaging/deb/prepare-package.sh \
		$(DEB_BINARY) \
		$(VERSION) \
		$(RELEASE) \
		$(DEB_ARCH) \
		$(DEB_PACKAGE_DIR)
	SOURCE_DATE_EPOCH=$(DEB_SOURCE_DATE_EPOCH) GO="$(GO)" packaging/report/deb/prepare-package.sh \
		$(DEB_REPORT_BINARY) \
		$(VERSION) \
		$(RELEASE) \
		$(DEB_ARCH) \
		$(DEB_REPORT_PACKAGE_DIR)

# Build the Debian packages
deb: deb-prepare
	@echo "Building $(DEB_PACKAGE_FILE) and $(DEB_REPORT_PACKAGE_FILE)..."
	SOURCE_DATE_EPOCH=$(DEB_SOURCE_DATE_EPOCH) \
		dpkg-deb --build --root-owner-group $(DEB_PACKAGE_DIR) $(DEB_PACKAGE_FILE)
	SOURCE_DATE_EPOCH=$(DEB_SOURCE_DATE_EPOCH) \
		dpkg-deb --build --root-owner-group $(DEB_REPORT_PACKAGE_DIR) $(DEB_REPORT_PACKAGE_FILE)
	@echo "Debian packages created: $(DEB_PACKAGE_FILE) $(DEB_REPORT_PACKAGE_FILE)"

# Install the Debian package and resolve dependencies. An installed report needs the
# identical version, and apt would remove it if it got resman alone.
deb-install: deb
	@set -- $(abspath $(DEB_PACKAGE_FILE)); \
	if [ "$$(dpkg-query -W -f='$${db:Status-Status}' $(REPORT_NAME) 2>/dev/null)" = installed ]; then \
		set -- "$$@" $(abspath $(DEB_REPORT_PACKAGE_FILE)); \
	fi; \
	echo "Installing $$*..."; \
	sudo apt-get install -y "$$@"

# ============================================================================
# CONTAINER
# ============================================================================

# Build the supported rootful Podman image.
container-build:
	@echo "Building container image with sudo podman..."
	sudo podman build --tag $(PROJECT_NAME):$(VERSION) --file packaging/docker/Dockerfile .

# Run the supported host-wide container contract. The host paths must exist;
# see docs/CONTAINER.md for configuration and NSS/SSSD requirements.
container-run:
	@echo "Running host-wide resman container with sudo podman..."
	sudo podman run --rm --name resman \
		--privileged --pid=host --cgroupns=host --network=host \
		--security-opt label=disable \
		-v /sys/fs/cgroup:/sys/fs/cgroup:rw \
		-v /etc/resman:/etc/resman:rw \
		-v /etc/passwd:/etc/passwd:ro \
		-v /etc/group:/etc/group:ro \
		-v /etc/nsswitch.conf:/etc/nsswitch.conf:ro \
		-v /var/lib/resman:/var/lib/resman:rw \
		-v /var/log/resman:/var/log/resman:rw \
		$(PROJECT_NAME):$(VERSION)

# ============================================================================
# UTILITIES
# ============================================================================

# Clean build artifacts.
clean:
	@echo "Cleaning build artifacts..."
	rm -rf $(PROJECT_NAME) $(PROJECT_NAME)-static $(REPORT_NAME)
	rm -rf $(BUILD_DIR) $(DIST_DIR) coverage.out coverage.html
	rm -rf $(PROJECT_NAME)-$(VERSION)
	$(GO) clean

# ============================================================================
# DOCUMENTATION
# ============================================================================

# Man-page build directory.
MAN_SRC_DIR = docs
MAN_BUILD_DIR = $(BUILD_DIR)/man
MAN_SOURCE = $(MAN_SRC_DIR)/resman.8
MAN_GZIPPED = $(MAN_BUILD_DIR)/resman.8.gz
MAN_HTML = $(MAN_BUILD_DIR)/resman.html

# Man-page installation directory.
MAN_INSTALL_DIR = /usr/share/man/man8

# Create the man-page build directory.
man-dirs:
	@mkdir -p $(MAN_BUILD_DIR)

# Generate the compressed man page.
man: man-dirs $(MAN_SOURCE)
	@echo "Generating man page..."
	@gzip -k -c $(MAN_SOURCE) > $(MAN_GZIPPED)
	@echo "Man page generated: $(MAN_GZIPPED)"

# Generate HTML from the man page.
man-html: man-dirs $(MAN_SOURCE)
	@echo "Generating HTML documentation..."
	@groff -mandoc -Thtml $(MAN_SOURCE) > $(MAN_HTML)
	@echo "HTML documentation generated: $(MAN_HTML)"

# Display the man page locally.
view-man: man
	@echo "Displaying man page..."
	@gunzip -c $(MAN_GZIPPED) | nroff -man | less -R || \
	echo "Install 'less' for better viewing, or use: cat $(MAN_SOURCE)"

# Install the man page.
install-man: man
	@echo "Installing man page..."
	@sudo install -d $(MAN_INSTALL_DIR)
	@sudo install -m 644 $(MAN_GZIPPED) $(MAN_INSTALL_DIR)/
	@if command -v mandb >/dev/null 2>&1; then \
                sudo mandb -q; \
                echo "Man database updated"; \
	else \
                echo "Note: 'mandb' not found, manual cache update may be needed"; \
	fi
	@echo "Man page installed to $(MAN_INSTALL_DIR)/"

# Uninstall the man page.
uninstall-man:
	@echo "Uninstalling man page..."
	@sudo rm -f $(MAN_INSTALL_DIR)/resman.8.gz
	@if command -v mandb >/dev/null 2>&1; then \
                sudo mandb -q; \
                echo "Man database updated"; \
	fi
	@echo "Man page uninstalled"

# Generate all documentation.
docs: man man-html
	@echo "All documentation generated in $(MAN_BUILD_DIR)/"

# ============================================================================
# TARGET ALL-INCLUSIVE
# ============================================================================

# Build every distribution artifact: binaries, RPM, DEB, and documentation.
all-with-packages: clean deps test lint build rpm deb docs
	@echo "Complete build with all packages finished!"
	@echo "RPM: $(RPMBUILD_DIR)/RPMS/*/*.rpm"
	@echo "DEB: $(DEB_BUILD_DIR)/*.deb"
	@echo "Man page: $(MAN_GZIPPED)"
	@echo "HTML docs: $(MAN_HTML)"

# ============================================================================
# HELP
# ============================================================================

help:
	@echo "Resource Manager Go - Makefile"
	@echo ""
	@echo "Available targets:"
	@echo "  DEVELOPMENT:"
	@echo "    build        - Build the local binary"
	@echo "    build-report - Build the optional node report (needs PAM headers)"
	@echo "    release      - Build release binaries for multiple architectures"
	@echo "    static       - Build a static binary"
	@echo "    test         - Run unit tests"
	@echo "    test-cover   - Run tests and generate a coverage report"
	@echo "    test-functional-smolvm-mcp-filter-reload - Run acknowledged MCP filter reload in SmolVM"
	@echo "    test-functional-smolvm-psi-refresh - Verify PSI refresh neutrality or report BLOCKED"
	@echo "    test-functional-smolvm-preflight - Check SmolVM/KVM prerequisites"
	@echo "    test-functional-smolvm-unit - Test the host harness without KVM"
	@echo "    test-functional-real-kernel-unit - Test packaged-service host sequencing"
	@echo "    test-functional-systemd239-unit - Test the EL8/systemd 239 QEMU harness"
	@echo "    test-functional-systemd239-qemu - Qualify RESMAN_EL8_RPM on RESMAN_EL8_QEMU_HOST"
	@echo "    test-functional-cpu-delegation-unit - Test the EL8 cpu-delegation harness"
	@echo "    test-functional-cpu-delegation-qemu - Reproduce the EL8 cpu-delegation refusal"
	@echo "    test-functional-early-boot-unit - Test the early-boot qualification harness"
	@echo "    test-functional-early-boot-qemu - Qualify the early-boot start on one EL platform"
	@echo "    test-functional-node-report-unit - Test the node report harness without containers"
	@echo "    test-functional-node-report-guests - Qualify the packaged node report on EL8/EL9/EL10 and Debian"
	@echo "    test-functional-io-device-weight-unit - Test the IODeviceWeight QEMU harness"
	@echo "    test-functional-io-device-weight-qemu - Characterize IODeviceWeight on EL8/EL9/EL10"
	@echo "    test-functional-io-device-weight-attribution-qemu - Attribute the EL8/UEK BFQ path limit"
	@echo "    test-functional-io-device-weight-effect-unit - Test the packaged-daemon contention harness"
	@echo "    test-functional-io-device-weight-effect-qemu - Qualify BFQ/io.cost effect on exact OL9/RHCK"
	@echo "    test-functional-real-kernel-psi - Collect PSI evidence on RESMAN_REAL_KERNEL_HOST"
	@echo "    test-functional-real-kernel-block-io - Collect all-dimension I/O evidence on RESMAN_REAL_KERNEL_HOST"
	@echo "    test-functional-real-kernel-cpu-points - Prove CPU Points on RESMAN_REAL_KERNEL_HOST"
	@echo "    test-functional-final - Run the final required semantic scenario matrix"
	@echo "    test-functional-final-unit - Test final-matrix failure and capability semantics"
	@echo "    ci-quality    - Run the quality gates shared by pull requests and releases"
	@echo "    verify-format - Fail when tracked Go files are not gofmt-clean"
	@echo "    verify-modules - Verify module files are tidy and unchanged"
	@echo "    verify-promtool - Require promtool for the strict CI gate"
	@echo "    verify-contracts - Verify mechanically checkable architectural contracts"
	@echo "    lint         - Run the complete golangci-lint gate"
	@echo "    lint-required - Require golangci-lint without falling back to go vet"
	@echo "    lint-install - Install the pinned golangci-lint version"
	@echo "    fmt          - Format the code"
	@echo ""
	@echo "  DEPENDENCIES:"
	@echo "    deps-check      - List available module updates"
	@echo "    deps-check-json - Emit available module updates as JSON"
	@echo "    deps-verify     - Verify downloaded module checksums"
	@echo "    deps-vuln       - Fail on reachable Go vulnerabilities"
	@echo "    deps-vuln-install - Install the pinned govulncheck version"
	@echo "    deps-audit      - Run all non-mutating dependency gates"
	@echo "    deps-weekly     - Write the periodic dependency report"
	@echo "    deps-report     - Write the dependency report and raw inputs"
	@echo "    deps-test       - Run quality gates and bounded fuzzing"
	@echo "    deps-update     - Update one MODULE from clean module files"
	@echo "    deps-update-core - Update the explicit direct module set"
	@echo ""
	@echo "  INSTALLATION:"
	@echo "    install      - Install locally (binary, config, service)"
	@echo "    install-man  - Install only the man page"
	@echo "    uninstall    - Uninstall ResMan"
	@echo "    uninstall-man - Uninstall only the man page"
	@echo ""
	@echo "  PACKAGING:"
	@echo "    rpm          - Build the resman and resman-report RPMs (needs PAM headers)"
	@echo "    rpm-install  - Build the RPMs and install resman"
	@echo "    deb          - Build the resman and resman-report Debian packages (needs PAM headers)"
	@echo "    deb-install  - Build the Debian packages and install resman, and resman-report if it is installed"
	@echo ""
	@echo "  DOCUMENTATION:"
	@echo "    man          - Generate the compressed man page"
	@echo "    man-html     - Generate HTML documentation"
	@echo "    docs         - Generate all documentation"
	@echo "    view-man     - Display the man page locally"
	@echo ""
	@echo "  CONTAINER:"
	@echo "    container-build - Build the image with sudo podman"
	@echo "    container-run   - Run the supported host-wide container contract"
	@echo ""
	@echo "  UTILITIES:"
	@echo "    clean        - Remove build artifacts"
	@echo "    help         - Show this message"
	@echo ""
	@echo "  META TARGETS:"
	@echo "    all          - clean + test + lint + build"
	@echo "    all-with-packages - clean + test + lint + build + rpm + deb + docs"
	@echo ""
	@echo "Configurable variables:"
	@echo "  VERSION=$(VERSION)"
	@echo "  RELEASE=$(RELEASE)"
	@echo "  ARCHES=$(ARCHES)"
	@echo "  DEPS_REPORT_DIR=$(DEPS_REPORT_DIR)"
	@echo "  GOVULNCHECK_VERSION=$(GOVULNCHECK_VERSION)"
	@echo "  MAN_INSTALL_DIR=$(MAN_INSTALL_DIR)"
	@echo "  DEB_MAINTAINER=$(DEB_MAINTAINER)"

# ============================================================================
# DEFAULT TARGET
# ============================================================================
.DEFAULT_GOAL := help
