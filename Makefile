test:
	python3 -m unittest discover -s tests

check:
	TINYGUY_CONFIG=config/TEMPLATE.toml.example PYTHONPATH=lib python3 -m tinyguy.render check
	for f in config/*.toml; do [ -e "$$f" ] || continue; TINYGUY_CONFIG=$$f PYTHONPATH=lib python3 -m tinyguy.render check || exit 1; done
	bash -n install.sh bin/dev bin/claude-term bin/claude-shell bin/copy-shell setup/*.sh setup/usb/build-usb.sh
	@if command -v shellcheck >/dev/null; then shellcheck -S warning install.sh bin/dev bin/claude-term bin/claude-shell bin/copy-shell setup/*.sh setup/usb/build-usb.sh && shellcheck -S warning -s sh setup/usb/late.sh; else echo "(shellcheck not installed: CI runs it)"; fi
	@if command -v actionlint >/dev/null; then actionlint; else echo "(actionlint not installed)"; fi
	python3 -m py_compile dashboard/*.py lib/tinyguy/*.py migrations/*.py
	$(MAKE) test

dashboard:
	TINYGUY_DASHBOARD_LISTEN=127.0.0.1:18801 python3 dashboard/server.py

.PHONY: test check dashboard
