-include .env

build:
	go install

generate:
	go generate ./...

test:
	go test -v -cover -timeout=120s -parallel=4 ./...

testacc:
	SYNOLOGY_HOST=$(SYNOLOGY_HOST) SYNOLOGY_USER=$(SYNOLOGY_USER) SYNOLOGY_PASSWORD=$(SYNOLOGY_PASSWORD) \
	SYNOLOGY_OTP_SECRET=$(SYNOLOGY_OTP_SECRET) SYNOLOGY_SKIP_CERT_CHECK=$(SYNOLOGY_SKIP_CERT_CHECK) \
	SYNOLOGY_TLS_SPKI_SHA256=$(SYNOLOGY_TLS_SPKI_SHA256) SYNOLOGY_CA_FILE=$(SYNOLOGY_CA_FILE) \
	SYNOLOGY_ACC_EXTERNAL=$(SYNOLOGY_ACC_EXTERNAL) SYNOLOGY_ACC_WRITE_PREFIX=$(SYNOLOGY_ACC_WRITE_PREFIX) \
	SYNOLOGY_ACC_WRITE_SETTINGS=$(SYNOLOGY_ACC_WRITE_SETTINGS) SYNOLOGY_ACC_WRITE_ALLOW=$(SYNOLOGY_ACC_WRITE_ALLOW) \
	TF_ACC=1 go test -v -cover -timeout 120m ./...

lint:
	go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run ./...

SITE = uv run --no-project --with-requirements website/requirements.txt mkdocs

site:
	$(SITE) build --strict

site-serve:
	$(SITE) serve

.PHONY: build generate test testacc lint site site-serve
