.PHONY: build cia run

build:
	./scripts/build-3ds.sh

cia:
	./scripts/build-3ds.sh cia

run: build
	./scripts/run-azahar.sh

# build/wasi.mod selects the same patched Whatsmeow used on the console.
.PHONY: test
test:
	go test ./...
	GOOS=wasip1 GOARCH=wasm go test -modfile=build/wasi.mod -exec 'node $(CURDIR)/scripts/test-console.mjs' ./cmd/consolelink
