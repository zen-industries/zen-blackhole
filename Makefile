.PHONY: test build image acceptance soak

test:
	go test -race ./...
	go vet ./...

build:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/zen-blackhole-linux-amd64 ./cmd/zen-blackhole
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/zen-blackhole-linux-arm64 ./cmd/zen-blackhole

image:
	docker build -t zen-blackhole:local .

acceptance:
	python3 scripts/acceptance.py

soak:
	python3 scripts/acceptance.py --soak --output artifacts/soak
