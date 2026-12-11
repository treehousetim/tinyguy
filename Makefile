SHELL := /bin/bash
# What CI runs shellcheck on (bash -n: every script).
SHELLCHECKED := install.sh bin/dev bin/claude-term bin/claude-shell bin/copy-shell setup/*.sh setup/usb/build-usb.sh \
	tests/container/run.sh tests/container/plugins.sh
SCRIPTS := $(SHELLCHECKED) bin/agent-window bin/git-credential-tinyguy tests/container/ssh.sh

# Tiny Guy's program, into this checkout (what the machines run: setup/build-tinyguy.sh).
build:
	CGO_ENABLED=0 go build -trimpath -o bin/tinyguy ./cmd/tinyguy

test:
	go test ./...

check: build
	@out=$$(gofmt -l cmd internal tests); if [ -n "$$out" ]; then echo "gofmt -w these:"; echo "$$out"; exit 1; fi
	go vet ./...
	GOOS=linux go vet ./...
	GOOS=linux go vet -tags containertest ./tests/container/tgtest
	GOOS=linux CGO_ENABLED=0 go build -o /dev/null ./cmd/tinyguy
	TINYGUY_CONFIG=config/TEMPLATE.toml.example bin/tinyguy render check
	for f in config/*.toml; do [ -e "$$f" ] || continue; TINYGUY_CONFIG=$$f bin/tinyguy render check || exit 1; done
	for f in $(SCRIPTS); do bash -n "$$f" || exit 1; done
	@if command -v shellcheck >/dev/null; then shellcheck -S warning $(SHELLCHECKED) && shellcheck -S warning -s sh setup/usb/late.sh; else echo "(shellcheck not installed: CI runs it)"; fi
	@if command -v actionlint >/dev/null; then actionlint; else echo "(actionlint not installed)"; fi
	python3 -m py_compile lib/tinyguy/*.py migrations/*.py   # the plugin API and the migrations' first steps stay Python
	python3 -m unittest tests.test_pluginapi   # plugin API v1, reading the files Tiny Guy writes
	@if command -v node >/dev/null; then $(MAKE) --no-print-directory js; else echo "(node not installed: CI runs the JavaScript tests)"; fi
	$(MAKE) --no-print-directory test

# The dashboard's JavaScript (termbar.js, sshguide.js), run in node. go test runs more of it in
# node (internal/dashboard: termbar_test.go, and jsui_test.go for plugins.js and app.js's agent
# buttons) and skips those tests where node isn't installed.
js:
	python3 -m unittest tests.test_termbar tests.test_sshguide

dashboard: build
	TINYGUY_DASHBOARD_LISTEN=127.0.0.1:18801 bin/tinyguy dashboard

.PHONY: build test check js dashboard
