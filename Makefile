.PHONY: build setup install test test-race test-web test-browser verify docs-check clean

BIN_DIR ?= bin
INSTALL_DIR ?= $(HOME)/.local/bin

build:
	mkdir -p $(BIN_DIR)
	./scripts/go.sh build -o $(BIN_DIR)/aid ./cmd/aid
	./scripts/go.sh build -o $(BIN_DIR)/dashboard ./cmd/dashboard
	./scripts/go.sh build -o $(BIN_DIR)/aid-control ./cmd/aid-control
	./scripts/go.sh build -o $(BIN_DIR)/agent-artifacts ./cmd/agent-artifacts

install: build
	@mkdir -p "$(INSTALL_DIR)"
	@case "$(BIN_DIR)" in \
		/*) target="$(BIN_DIR)/aid" ;; \
		*) target="$(CURDIR)/$(BIN_DIR)/aid" ;; \
	esac; \
	dest="$(INSTALL_DIR)/aid"; \
	if [ -L "$$dest" ]; then \
		cur="$$(readlink "$$dest")"; \
		case "$$cur" in \
			*/ai-dashboard-runtime/operator/aid) \
				echo "aid is already managed by AID service ($$cur). Run 'aid service update --source' to update." >&2; \
				exit 0 ;; \
			"$$target") \
				exit 0 ;; \
			*) \
				echo "Refusing to overwrite unrelated symlink $$dest -> $$cur" >&2; \
				exit 1 ;; \
		esac; \
	elif [ -e "$$dest" ]; then \
		echo "Refusing to overwrite existing file $$dest" >&2; \
		exit 1; \
	fi; \
	ln -s "$$target" "$$dest"

	@case ":$$PATH:" in *":$(INSTALL_DIR):"*) ;; *) \
		printf 'Add %s to PATH in future zsh sessions:\n' "$(INSTALL_DIR)"; \
		if [ "$(INSTALL_DIR)" = "$$HOME/.local/bin" ]; then \
			printf '%s\n' 'printf '\''%s\n'\'' '\''export PATH="$$HOME/.local/bin:$$PATH"'\'' >> ~/.zshrc && source ~/.zshrc'; \
		else \
			/bin/zsh -fc 'line="export PATH=$${(q)1}:\$$PATH"; print -r -- "printf '\''%s\\n'\'' $${(qq)line} >> ~/.zshrc && source ~/.zshrc"' -- "$(INSTALL_DIR)"; \
		fi ;; esac

setup: install
	"$(BIN_DIR)/aid" setup

test:
	./scripts/go.sh test ./...

test-race:
	./scripts/go.sh test -race ./...

test-web:
	node --test 'internal/web/tests/*.test.mjs' scripts/dev.test.mjs

test-browser:
	npm run test:browser

docs-check:
	node scripts/check-docs.mjs

verify:
	./scripts/verify.sh --docs
	$(MAKE) build

clean:
	rm -rf $(BIN_DIR)
