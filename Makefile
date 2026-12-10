.PHONY: fmt imports fix vet staticcheck vulncheck tidy test build build-cli check install-hooks

GOIMPORTS_VERSION   ?= v0.42.0
STATICCHECK_VERSION ?= 2026.1
GOVULNCHECK_VERSION ?= v1.1.4

fmt:
	go fmt ./...
	gofmt -s -w .

imports:
	go run golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION) -w .

fix:
	go fix ./...

vet:
	go vet ./...

staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

tidy:
	go mod tidy

test:
	go test -v ./...

build:
	go build ./...

build-cli:
	go build -o bin/schematic ./cmd/schematic

check: fmt imports fix vet staticcheck vulncheck test build

install-hooks:
	chmod +x .githooks/pre-push
	git config core.hooksPath .githooks
