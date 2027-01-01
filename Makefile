# swarmwatch developer tasks. `make help` lists them.

GO            ?= go
VERSION       ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS       := -s -w -X main.version=$(VERSION)
BIN           := bin/swarmwatch
GOLANGCI_VER  := v2.15.0
GOLANGCI      := $(shell command -v golangci-lint 2>/dev/null || echo "$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VER)")

.PHONY: help all build ui ui-test test race lint fmt fixtures-check run clean size chart-test \
        deploy-test k8s-preflight k8s-secrets k8s-install k8s-verify k8s-teardown local-start local-verify local-stop release-test

help: ## show this help
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-16s %s\n", $$1, $$2}'

all: ui build ## build the UI, then the binary with the UI embedded

build: ## build bin/swarmwatch
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/swarmwatch

ui: ## build the web UI into ui/dist
	cd ui && npm ci --no-audit --no-fund && npm run build

ui-test: ## typecheck and unit-test the UI
	cd ui && npm run typecheck && npm test

test: ## go unit and fixture tests
	$(GO) test ./...

race: ## go tests with the race detector
	$(GO) test -race ./...

lint: ## golangci-lint (uses a local install, else go run)
	$(GOLANGCI) run ./...

fmt: ## format Go code
	$(GOLANGCI) fmt ./...

# testdata, the built-in demo data, and any deploy/*/fixtures dirs present
# in this checkout.
FIXTURE_DIRS := $(wildcard testdata internal/demo/data deploy/*/fixtures)

fixtures-check: ## fail if committed fixtures contain obvious personal data, or the demo data is stale
	@! grep -rInE '@(gmail|outlook|hotmail|icloud)\.com|/Users/[a-z]|/home/[a-z]+/|C:\\\\Users|(^|[^0-9A-Za-z.])([0-9]{1,3}\.){3}[0-9]{1,3}' $(FIXTURE_DIRS) \
		|| (echo "fixtures-check: personal data found in testdata (see above)"; exit 1)
	@$(GO) run ./tools/demodata -check

run: build ## run serve against ./swarmwatch-dev.db
	$(BIN) serve -db swarmwatch-dev.db

size: ## print the release binary size (acceptance: < 80 MB)
	@$(MAKE) --no-print-directory build >/dev/null && ls -lh $(BIN) | awk '{print $$5, $$9}'

chart-test: ## helm lint --strict and the chart's render tests (API exposure and auth rules)
	helm lint --strict deploy/helm/swarmwatch --set ingest.token.existingSecret=x
	deploy/helm/swarmwatch/ci/render-test.sh

release-test: ## release pipeline tests: actionlint, shellcheck, workflow structure, formula and tap push (docs/RELEASING.md)
	actionlint
	shellcheck scripts/*.sh
	ruby scripts/test-release-workflow.rb
	bash scripts/test-tap-push.sh
	SW_ALLOW_UNRELEASED=1 scripts/check-release-config.sh v$$(awk '$$1 == "version:" {print $$2}' deploy/helm/swarmwatch/Chart.yaml)

# Deployment (AGENTS.md). Variables: CONTEXT (required for changes), NS,
# SCENARIO (team-token (default) | team-oidc | single-user), ARGS (extra flags, e.g. --json).
NS       ?= swarmwatch
SCENARIO ?= team-token
DEPLOY_FLAGS = $(if $(CONTEXT),--context $(CONTEXT)) --namespace $(NS)

deploy-test: ## shellcheck + offline tests of hack/deploy (exit codes, --json schema, no secret leaks)
	shellcheck -x hack/deploy/*.sh
	hack/deploy/test.sh

k8s-preflight: ## read-only cluster checks (CONTEXT=, NS=, SCENARIO=, ARGS=--json)
	hack/deploy/preflight.sh $(DEPLOY_FLAGS) --scenario $(SCENARIO) $(ARGS)

k8s-secrets: ## create the scenario's Secrets from fresh randomness (idempotent, prints no values)
	hack/deploy/secrets.sh $(DEPLOY_FLAGS) --scenario $(SCENARIO) $(ARGS)

k8s-install: ## render + server dry run, then helm upgrade --install --wait (ARGS=--dry-run to stop early)
	hack/deploy/install.sh $(DEPLOY_FLAGS) --scenario $(SCENARIO) $(ARGS)

k8s-verify: ## helm test + health and fail-closed checks
	hack/deploy/verify.sh $(DEPLOY_FLAGS) $(ARGS)

k8s-teardown: ## helm uninstall; data kept unless ARGS=--delete-data
	hack/deploy/teardown.sh $(DEPLOY_FLAGS) $(ARGS)

local-start: ## start the local binary in the background (ARGS=--data-dir DIR)
	hack/deploy/local.sh start $(ARGS)

local-verify: ## health + a synthetic span read back as a run
	hack/deploy/local.sh verify $(ARGS)

local-stop: ## stop the local binary (data kept)
	hack/deploy/local.sh stop $(ARGS)

clean: ## remove build output
	rm -rf bin dist
