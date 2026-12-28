VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/mtzatzos/orchestra/internal/cli.Version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/arm64 linux/amd64

.PHONY: build web test test-rex release clean

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/orc ./cmd/orc

web:
	cd web && npm ci --no-audit --no-fund && npm run build

test:
	go vet ./...
	go test -race ./...

# Uses the real Rex server, in a session that the test makes and removes.
test-rex:
	ORCHESTRA_REX_TEST=1 go test -count=1 ./internal/runtime/rex

release: web
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
	  echo "$$p"; \
	  CGO_ENABLED=0 GOOS=$${p%/*} GOARCH=$${p#*/} go build -trimpath -ldflags '$(LDFLAGS)' -o dist/orc-$${p%/*}-$${p#*/} ./cmd/orc || exit 1; \
	done
	cd dist && shasum -a 256 orc-* > SHA256SUMS

clean:
	rm -rf bin dist
