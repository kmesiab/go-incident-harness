GO ?= go
DOCKER ?= docker
IMAGE ?= incident-worker:local
BROWSER_IMAGE ?= incident-worker:browser

.PHONY: build test vet race check worker-image browser-image integration
build:
	mkdir -p bin
	$(GO) build -trimpath -o bin/incident ./cmd/incident
test:
	$(GO) test ./...
vet:
	$(GO) vet ./...
race:
	$(GO) test -race ./...
check: fmt-check vet race build
worker-image:
	"$(DOCKER)" build -t $(IMAGE) .
browser-image:
	"$(DOCKER)" build --target browser -t $(BROWSER_IMAGE) .
integration: build worker-image browser-image
	@selected=$$(command -v "$(DOCKER)") || exit 1; \
	case "$$selected" in /*) ;; *) selected="$$PWD/$$selected";; esac; \
	dir=$$(mktemp -d) || exit 1; trap 'rm -rf -- "$$dir"' EXIT; \
	ln -s "$$selected" "$$dir/docker" && \
	PATH="$$dir:$$PATH" BASE_IMAGE="$(IMAGE)" BROWSER_IMAGE="$(BROWSER_IMAGE)" \
	$(GO) test -count=1 -tags=docker_integration -timeout=25m -v ./tests/integration

.PHONY: fmt-check vuln-check inventory
fmt-check:
	@test -z "$$(gofmt -l cmd internal)" || (echo "Go formatting check failed"; exit 1)
vuln-check:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...
inventory:
	mkdir -p bin
	$(GO) list -m -json all > bin/modules.jsonl

.PHONY: enterprise-image enterprise-inventory
enterprise-image:
	"$(DOCKER)" build --target enterprise -t incident-worker:enterprise .
enterprise-inventory: enterprise-image
	"$(DOCKER)" run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --tmpfs /workspace:rw,nosuid,nodev,uid=10001,gid=10001,mode=0700 --tmpfs /tmp:rw,nosuid,nodev --entrypoint /bin/bash incident-worker:enterprise -ec 'test "$$(id -u)" = 10001; for tool in git gh aws az terraform mongosh psql python3 curl jq rg; do command -v "$$tool"; done; az version; terraform version; mongosh --version'
