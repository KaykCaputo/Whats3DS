.PHONY: build cia run

build:
	./scripts/build-3ds.sh

cia:
	./scripts/build-3ds.sh cia

run: build
	./scripts/run-azahar.sh
