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

test:
	go test ./...

lint:
	go vet ./...
	test -z "$$(gofmt -l .)"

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

.PHONY: build dist test lint install install-skill
