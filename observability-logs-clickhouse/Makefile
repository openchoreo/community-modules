CFG_DIR := internal/api
OAPI_CODEGEN_VERSION ?= v2.5.1
SPEC := https://raw.githubusercontent.com/openchoreo/openchoreo/main/openapi/observability-logs-adapter-api.yaml

.PHONY: oapi-codegen-install openapi-codegen unit-test integration-test

oapi-codegen-install:
	go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION)

openapi-codegen: oapi-codegen-install
	cd $(CFG_DIR) && $(shell go env GOPATH)/bin/oapi-codegen --config cfg-models.yaml $(SPEC)
	cd $(CFG_DIR) && $(shell go env GOPATH)/bin/oapi-codegen --config cfg-server.yaml $(SPEC)

MODULE_NAME := $(notdir $(CURDIR))

unit-test:
	go test -coverprofile=coverage.out ./...
	mv coverage.out ../$(MODULE_NAME)-coverage.out

# Needs a ClickHouse server. Set CLICKHOUSE_TEST_ENDPOINT, and CLICKHOUSE_TEST_USERNAME and
# CLICKHOUSE_TEST_PASSWORD unless it has a default user without a password.
integration-test:
	@test -n "$(CLICKHOUSE_TEST_ENDPOINT)" || { echo "CLICKHOUSE_TEST_ENDPOINT is not set"; exit 1; }
	go test -count=1 -run '^TestIntegration' ./internal/clickhouse/
