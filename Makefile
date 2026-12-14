VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X github.com/heysubinoy/remora/internal/version.Version=$(VERSION) -X github.com/heysubinoy/remora/internal/version.Commit=$(COMMIT)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

.PHONY: all ui build test test-go test-web dev demo release docker clean

all: ui build

ui:                       ## Build the web UI into internal/web/dist (embedded in the binary)
	cd web && npm ci --no-audit --no-fund && npm run build

build:                    ## Build ./bin/remora for this machine
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/remora ./cmd/remora

test: test-go test-web

test-go:
	go vet ./...
	go test -race -count=1 ./...

test-web:
	cd web && npm run typecheck && npm test && npm run contrast

demo: build              ## Run a server with a sample pipeline and a built-in machine
	./bin/remora server --demo --data ./data

dev:                      ## UI with hot reload against a demo server on :8099
	(./bin/remora server --demo --addr :8099 --data ./data &) ; cd web && npm run dev

release: ui               ## Cross-compile agent/server binaries into dist/
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; ext=$$( [ $$os = windows ] && echo .exe ); \
	  echo "→ $$os/$$arch"; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/remora-$$os-$$arch$$ext ./cmd/remora; \
	done
	cd dist && sha256sum remora-* > SHA256SUMS

docker:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t remora:$(VERSION) .

clean:
	rm -rf bin dist internal/web/dist/assets internal/web/dist/index.html internal/web/dist/favicon.svg
