RUN := docker compose run --rm -T dev
# Without the leading "v": v0.1.0 -> 0.1.0, the same as a release build.
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty 2>/dev/null || echo dev))
LDFLAGS := -s -w -X main.version=$(VERSION)
# Archive timestamps come from the last commit, so the same commit gives the same archives.
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)

.PHONY: build test e2e lint fmt dist dist-local shell clean image

image:
	docker compose build

build:
	$(RUN) env CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags '$(LDFLAGS)' -o bin/askpw ./cmd/askpw

# -race needs cgo, which only the tests use.
test:
	$(RUN) env CGO_ENABLED=1 go test -race ./internal/... ./cmd/...

e2e:
	$(RUN) go test -count=1 -timeout 20m ./test/e2e/...

lint:
	$(RUN) sh -c 'test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }; go vet ./...'

fmt:
	$(RUN) gofmt -w .

dist:
	$(RUN) make dist-local VERSION=$(VERSION) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH)

# Runs wherever Go is installed: the dev container, or the release job.
# dist/ is emptied, not removed, so only dist/ itself needs to be writable.
dist-local:
	set -e; mkdir -p dist; find dist -mindepth 1 -delete; \
	for arch in amd64 arm64; do \
	  d=askpw_$(VERSION)_linux_$$arch; mkdir -p dist/$$d; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o dist/$$d/askpw ./cmd/askpw; \
	  cp LICENSE README.md README.ja.md dist/$$d/; \
	  tar -C dist --sort=name --owner=0 --group=0 --numeric-owner --mode='a=rX,u+w' \
	    --mtime=@$(SOURCE_DATE_EPOCH) -cf - $$d | gzip -n > dist/$$d.tar.gz; \
	  find dist/$$d -delete; \
	done; cd dist && sha256sum *.tar.gz > SHA256SUMS

shell:
	docker compose run --rm dev bash

clean:
	rm -rf bin dist
