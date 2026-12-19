-include .env

build:
	go install

generate:
	go generate ./...

test:
	go test -v -cover -timeout=120s -parallel=4 ./...

testacc:
	SYNOLOGY_HOST=$(SYNOLOGY_HOST) SYNOLOGY_USER=$(SYNOLOGY_USER) SYNOLOGY_PASSWORD=$(SYNOLOGY_PASSWORD) TF_ACC=1 go test -v -cover -timeout 120m ./...

lint:
	go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run ./...

.PHONY: build generate test testacc lint
