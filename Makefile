# aimesh developer Makefile. The release workflow (.github/workflows/release.yml) runs `dist` and
# `smoke-dist` on a `v*` tag; locally they build unstamped archives in ./dist/ (gitignored).
.PHONY: build install test race race-all vet vet-all staticcheck-all fmt fmt-check dist smoke-dist windows-build build-all test-all boundary-check golden-run golden-run-exploremesh gate

# gate is the standard check. CI runs this target and nothing else, so this file defines green.
gate: fmt-check vet-all staticcheck-all build-all test-all race-all boundary-check golden-run golden-run-exploremesh
	@echo "gate: ALL GREEN"

# The repository root is a go.work container rather than a module, so a root `go … ./...` matches
# nothing. Module-wide targets iterate every workspace module under the repository root.
REPO_ROOT := $(shell pwd)

# MODULES sets the shell's positional parameters to the directory of every workspace module at or
# under the repository root. It fails when `go list -m` fails or yields no such module, so a broken
# workspace cannot let a module-wide target pass by iterating nothing.
MODULES = mods=$$(go list -m -f '{{.Dir}}') || { echo "go list -m failed" >&2; exit 1; }; \
	set --; \
	for d in $$mods; do case "$$d" in "$(REPO_ROOT)"|"$(REPO_ROOT)"/*) set -- "$$@" "$$d" ;; esac; done; \
	[ -n "$$*" ] || { echo "no workspace module under $(REPO_ROOT)" >&2; exit 1; }

# staticcheck is pinned and run with `go run`, so the gate needs no pre-installed binary.
STATICCHECK ?= go run honnef.co/go/tools/cmd/staticcheck@2026.2.2

build: build-all

# install installs aimesh into GOBIN (or GOPATH/bin) and removes any reviewmesh or exploremesh binary
# there, since a stale one would still run against state locations this build does not use.
install:
	go install ./cmd/aimesh
	@bin="$$(go env GOBIN)"; [ -n "$$bin" ] || bin="$$(go env GOPATH)/bin"; \
	for old in reviewmesh exploremesh; do \
	  if [ -e "$$bin/$$old" ]; then rm -f "$$bin/$$old" && echo "removed superseded binary $$bin/$$old"; fi; \
	done

build-all:
	@$(MODULES); for dir in "$$@"; do \
		case "$$dir" in \
			"$(REPO_ROOT)/scripts") echo "== skip build $$dir (stdlib-only tooling; compiled via 'make boundary-check') ==" ;; \
			*) echo "== build $$dir =="; (cd "$$dir" && go build ./...) || exit 1 ;; \
		esac; \
	done

# -count=1 bypasses the test cache: a cached result is keyed on build inputs, not on the files a test
# reads, so it can report a pass that no longer holds.
test-all:
	@$(MODULES); for dir in "$$@"; do \
		echo "== test $$dir =="; (cd "$$dir" && go test ./... -count=1) || exit 1; \
	done

# boundary-check enforces the modelcall import boundary and its vocabulary denylist.
boundary-check:
	@go run ./scripts/boundarycheck

# golden-run compares review output with its golden baseline. GOLDEN_UPDATE=1 re-captures it.
golden-run:
	@bash scripts/golden-run.sh

# golden-run-exploremesh compares fake-adapter explore runs (map and shortlist modes) with
# testdata/golden-run-exploremesh/. GOLDEN_UPDATE=1 re-captures it.
golden-run-exploremesh:
	@bash scripts/golden-run-exploremesh.sh

test: test-all

# race-all runs every package under the race detector.
race-all:
	@$(MODULES); for dir in "$$@"; do \
		echo "== race $$dir =="; (cd "$$dir" && go test -race ./... -count=1) || exit 1; \
	done

# race is a quick local loop over the most concurrent packages; the gate runs race-all.
race:
	go test -race ./internal/review/surface/acp ./internal/review/surface/mcp ./internal/review/manager/run ./internal/explore/pipeline ./internal/explore/surface/mcp

vet-all vet:
	@$(MODULES); for dir in "$$@"; do \
		echo "== vet $$dir =="; (cd "$$dir" && go vet ./...) || exit 1; \
	done

staticcheck-all:
	@$(MODULES); for dir in "$$@"; do \
		echo "== staticcheck $$dir =="; (cd "$$dir" && $(STATICCHECK) ./...) || exit 1; \
	done

# fmt-check fails on a gofmt error (such as a parse error) and on any file gofmt lists, because
# `gofmt -l` exits 0 even when files need formatting.
fmt-check:
	@out=$$(gofmt -l cmd internal scripts) || { echo "gofmt failed" >&2; exit 1; }; \
	if [ -n "$$out" ]; then \
		echo "gofmt drift (run 'make fmt'):"; echo "$$out"; exit 1; \
	fi; \
	echo "== gofmt: clean =="

fmt:
	gofmt -w .

# windows-build cross-compiles every module for Windows. It is not part of the gate.
windows-build:
	@$(MODULES); for dir in "$$@"; do \
		case "$$dir" in \
			"$(REPO_ROOT)/scripts") : ;; \
			*) echo "== windows-build $$dir =="; (cd "$$dir" && GOOS=windows go build ./...) || exit 1 ;; \
		esac; \
	done

dist:
	bash scripts/build-dist.sh

smoke-dist:
	bash scripts/smoke-dist.sh
