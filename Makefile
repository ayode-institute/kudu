.PHONY: build test test-fuse check install

build:
	go build -trimpath -o bin/kudu ./cmd/kudu

test:
	go test -race ./...

test-fuse:
	KUDU_FUSE_TEST=1 go test -race ./... -count=1

check:
	bash tests/check_headers.sh
	go vet ./...
	bash -n install.sh
	bash tests/install_test.sh

install:
	./install.sh
