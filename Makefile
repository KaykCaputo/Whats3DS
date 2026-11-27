.PHONY: build run

build:
	./scripts/build-3ds.sh

run: build
	./scripts/run-azahar.sh
