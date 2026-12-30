.PHONY: build cia run

build:
	./scripts/build-3ds.sh

cia:
	./scripts/build-3ds.sh cia

run: build
	./scripts/run-azahar.sh

# build/wasi.mod selects the same patched Whatsmeow used on the console.
.PHONY: test test-stress
test:
	sh scripts/test-build-version.sh
	@set -e; dir=$$(mktemp -d); trap 'rm -rf "$$dir"' EXIT; \
	$(CC) -std=c11 -Wall -Werror native/link/test_keyboard.c -o "$$dir/test_keyboard"; \
	$(CC) -std=c11 -Wall -Werror native/link/test_lid.c -o "$$dir/test_lid"; \
	cd "$$dir"; mkdir -p sdmc:/3ds/whats3ds; ./test_keyboard; ./test_lid
	python3 -B scripts/test-translations.py
	go test ./...
	go test -modfile=build/wasi.mod go.mau.fi/whatsmeow go.mau.fi/whatsmeow/appstate go.mau.fi/whatsmeow/types -run "^TestConsole"
	GOOS=wasip1 GOARCH=wasm go test -modfile=build/wasi.mod -exec 'node $(CURDIR)/scripts/test-console.mjs' ./cmd/consolelink

# Use the console module prepared by make build or make cia.
test-stress:
	go test -modfile=build/wasi.mod -count=1 -run '^TestStress' ./internal/whatsapp
	GOOS=wasip1 GOARCH=wasm go test -modfile=build/wasi.mod -exec 'node $(CURDIR)/scripts/test-console.mjs' -count=1 -run '^TestStress(MediaQueue|Reconnect)' ./cmd/consolelink
	# Run each native-service fixture in a fresh Node WASI instance.
	WHATS3DS_TEST_HARDWARE=1 GOOS=wasip1 GOARCH=wasm go test -modfile=build/wasi.mod -exec 'node $(CURDIR)/scripts/test-console.mjs' -count=1 -run '^TestStressMockedHardware$$' ./cmd/consolelink
	WHATS3DS_TEST_HARDWARE=1 GOOS=wasip1 GOARCH=wasm go test -modfile=build/wasi.mod -exec 'node $(CURDIR)/scripts/test-console.mjs' -count=1 -run '^TestStressMockedUpdateWrites$$' ./cmd/consolelink
