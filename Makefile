LINK := $(HOME)/bin/agfm

build:
	go build -o bin/agfm.new .
	mv bin/agfm.new bin/agfm # a new file: panels that run the old one keep working

# One binary for Apple silicon and Intel, as the releases have it.
VERSION ?= dev
export VERSION
dist:
	mkdir -p dist
	for a in arm64 amd64; do \
		CGO_ENABLED=0 GOOS=darwin GOARCH=$$a go build -trimpath -ldflags "-s -w -X main.version=$$VERSION" -o dist/agfm-$$a . || exit 1; \
	done
	lipo -create -output dist/agfm dist/agfm-arm64 dist/agfm-amd64
	codesign --force --sign - dist/agfm
	rm dist/agfm-arm64 dist/agfm-amd64
	tar -czf dist/agfm-macos-universal.tar.gz -C dist agfm -C .. LICENSE README.md skill
	rm dist/agfm
	cd dist && shasum -a 256 agfm-macos-universal.tar.gz > agfm-macos-universal.tar.gz.sha256

# AGFM_TEST_VOLUMES="/Volumes/A /Volumes/B" also tests moves between volumes, in new directories
# that the test deletes. A must be case-sensitive with hard links, B case-insensitive.
test:
	go test ./...

race-test:
	go test -race -timeout 120s ./...

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# The same versions here and in GitHub Actions, whatever is installed.
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOLANGCI := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0

lint: vet staticcheck golangci vulncheck

vet:
	go vet ./...

staticcheck:
	go run $(STATICCHECK) ./...

golangci:
	go run $(GOLANGCI) run

vulncheck:
	go run $(GOVULNCHECK) ./...

tidy:
	go mod tidy
	go mod vendor

# Fails when go.mod, go.sum or vendor do not match the code.
check-vendor:
	go mod tidy -diff
	go mod verify
	go mod vendor -o .vendor-check
	diff -r vendor .vendor-check; r=$$?; rm -rf .vendor-check; exit $$r

# The skill for Claude Code and Codex, as symlinks. An existing directory is left alone.
install-skill:
	for d in "$(HOME)/.claude" "$(HOME)/.codex"; do \
		if [ ! -d "$$d" ]; then continue; fi; \
		mkdir -p "$$d/skills" || exit 1; \
		if [ -e "$$d/skills/agfm" ] && [ ! -L "$$d/skills/agfm" ]; then echo "$$d/skills/agfm exists, left alone"; continue; fi; \
		ln -sfn "$(CURDIR)/skill/agfm" "$$d/skills/agfm" || exit 1; \
	done

# A symlink, so every later build is picked up at once.
install: build
	mkdir -p "$(HOME)/bin"
	ln -sfn "$(CURDIR)/bin/agfm" "$(LINK)"

.PHONY: build dist test race-test cover lint vet staticcheck golangci vulncheck tidy check-vendor install install-skill
