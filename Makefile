# Build, test and install the Zero-Auth Google Workspace MCP (gws-mcp) backend.
#   make build     compile backend/bin/gws-mcp
#   make test      Go tests + Apps Script scenario tests (needs node >= 18)
#   make install   build, install to ~/.local/bin and (re)start the user service
#   make docs      regenerate docs/tools.md from the binary
#   make dist      static release tarball in dist/ (VERSION=v1.2.3 ARCH=amd64|arm64 CC=...)

export GOTOOLCHAIN := local
GO      ?= go
BIN     := backend/bin/gws-mcp
VERSION := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty)
TAGS    := sqlite_fts5
ARCH    ?= $(shell $(GO) env GOARCH)
PKG      = gws-mcp-$(VERSION)-linux-$(ARCH)

.PHONY: build test test-go test-apps-script install docs dist clean

build:
	cd backend && CGO_ENABLED=1 nice $(GO) build -tags $(TAGS) -trimpath \
		-ldflags "-s -w -X main.version=$(VERSION)" -o bin/gws-mcp ./cmd/gws-mcp

test: test-go test-apps-script

test-go:
	cd backend && nice $(GO) test -tags $(TAGS) -count=1 ./...

test-apps-script: build
	node --test tests/apps-script/*.test.js

install: build
	deploy/install-backend.sh

# docs/tools.md: every MCP tool with all services enabled.
docs: build
	{ echo '# MCP tools'; echo; echo 'Generated with `make docs` (`gws-mcp tools` with all services, `TOOL_TIER=complete`, writes allowed).'; \
	  echo 'Set `TOOL_TIER=core` or `extended` to list fewer tools, and `MCP_ALLOW_WRITE=false` to hide the ones that change data.'; echo; \
	  ENABLED_SERVICES=all TOOL_TIER=complete MCP_ALLOW_WRITE=true $(BIN) tools; } > docs/tools.md

# A fully static binary (runs on any Linux of that architecture) plus the
# bundled Apps Script, deploy scripts and docs, as dist/$(PKG).tar.gz.
dist:
	rm -rf dist/$(PKG) dist/$(PKG).tar.gz
	mkdir -p dist/$(PKG)
	cd backend && CGO_ENABLED=1 GOOS=linux GOARCH=$(ARCH) CC=$(CC) nice $(GO) build \
		-tags '$(TAGS) sqlite_omit_load_extension netgo osusergo' -trimpath \
		-ldflags '-s -w -X main.version=$(VERSION) -linkmode external -extldflags "-static"' \
		-o ../dist/$(PKG)/gws-mcp ./cmd/gws-mcp
	scripts/bundle-apps-script.sh dist/$(PKG)/apps-script
	cp -r deploy docs LICENSE README.md CHANGELOG.md .env.example dist/$(PKG)/
	tar -C dist -czf dist/$(PKG).tar.gz $(PKG)
	@echo "wrote dist/$(PKG).tar.gz"

clean:
	rm -rf backend/bin dist
