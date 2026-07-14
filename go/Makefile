# xai-smart-router Makefile

.PHONY: test build-linux build-local tidy

test:
	CGO_ENABLED=0 go test ./...

tidy:
	go mod tidy

# Production artifact for Dokploy / linux containers
build-linux:
	mkdir -p ../bin
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o ../bin/xai-smart-router.so .

# Local shared lib (requires CGO toolchain matching current OS)
build-local:
	mkdir -p ../bin
	CGO_ENABLED=1 go build -buildmode=c-shared -o ../bin/xai-smart-router.so .
