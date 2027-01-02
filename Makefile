GO ?= go
DOCKER ?= docker
IMAGE ?= incident-worker:local
BROWSER_IMAGE ?= incident-worker:browser
GHIDRA_IMAGE ?= incident-worker:ghidra
BUGHUNTER_IMAGE ?= incident-worker:bughunter
MOBILE_IMAGE ?= incident-worker:mobile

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
check: thin fmt-check vet race build
	@for cfg in harness.example.yaml benchmarks/weird-earth/*.yaml personas/*.yaml; do bin/incident validate --config "$$cfg" || exit 1; done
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
	@test -z "$$(gofmt -l .)" || (echo "Go formatting check failed"; exit 1)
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

.PHONY: ghidra-image ghidra-inventory
ghidra-image:
	"$(DOCKER)" build --target ghidra -t $(GHIDRA_IMAGE) .
ghidra-inventory: ghidra-image
	"$(DOCKER)" run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --tmpfs /workspace:rw,nosuid,nodev,uid=10001,gid=10001,mode=0700 --tmpfs /tmp:rw,nosuid,nodev --entrypoint /bin/bash $(GHIDRA_IMAGE) -ec 'test "$$(id -u)" = 10001; for tool in analyzeHeadless ghidra-analyze find-ghidra java file objdump readelf; do command -v "$$tool"; done; java -version; find-ghidra; ghidra-analyze --help >/dev/null'
	GHIDRA_IMAGE="$(GHIDRA_IMAGE)" DOCKER="$(DOCKER)" "$(CURDIR)/worker/ghidra/test-wrapper.sh"

.PHONY: thin verify
# Count every physical production Go line, excluding *_test.go files.
# Comments, blank lines, tags and local additions in those files still count.
thin:
	@find . -name .git -prune -o -name '*.go' ! -name '*_test.go' -type f -exec awk 'END {print NR}' {} + | \
		awk '{total+=$$1} END {print total " / 3000 production Go lines (tests excluded)"; exit (total==0 || total>3000)}'
	@$(GO) list -f '{{.ImportPath}} {{join .Imports " "}}' ./... | awk -f .github/dependencies.awk

verify: check
	$(GO) test -run '^$$' -tags=docker_integration ./tests/integration
	$(MAKE) integration

.PHONY: bughunter-image bughunter-inventory
bughunter-image:
	"$(DOCKER)" build --target bughunter -t $(BUGHUNTER_IMAGE) .
bughunter-inventory: bughunter-image
	"$(DOCKER)" run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --tmpfs /workspace:rw,nosuid,nodev,exec,uid=10001,gid=10001,mode=0700 --tmpfs /tmp:rw,nosuid,nodev,exec --entrypoint /bin/bash $(BUGHUNTER_IMAGE) -ec 'test "$$(id -u)" = 10001; for tool in gcc clang make valgrind osv-scanner file objdump readelf; do command -v "$$tool"; done; osv-scanner --version; cd /tmp; printf "int main(int c,char**v){char b[1];__builtin_memcpy(b,v[0],2);return b[0];}\n" > t.c; gcc -g -fsanitize=address,undefined t.c -o tg; clang -g -fsanitize=address,undefined t.c -o tc; ASAN_OPTIONS=detect_leaks=0 ./tg x 2>&1 | grep -q "AddressSanitizer: stack-buffer-overflow" || { echo "gcc asan FAILED"; exit 1; }; echo "gcc asan OK"; ASAN_OPTIONS=detect_leaks=0 ./tc x 2>&1 | grep -q "AddressSanitizer: stack-buffer-overflow" || { echo "clang asan FAILED"; exit 1; }; echo "clang asan OK"'

.PHONY: mobile-image mobile-inventory
mobile-image:
	"$(DOCKER)" build --target mobile -t $(MOBILE_IMAGE) .
mobile-inventory: mobile-image
	"$(DOCKER)" run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --tmpfs /workspace:rw,nosuid,nodev,exec,uid=10001,gid=10001,mode=0700 --tmpfs /tmp:rw,nosuid,nodev,exec --entrypoint /bin/bash $(MOBILE_IMAGE) -ec 'test "$$(id -u)" = 10001; for tool in jadx apktool ktool plistutil java file objdump readelf analyzeHeadless rg; do command -v "$$tool"; done; jadx --version; apktool --version; ktool --help >/dev/null && echo ktool-ok; plistutil --version 2>/dev/null || true; java -version'
