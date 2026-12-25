export PATH := $(HOME)/.local/bin:/opt/homebrew/bin:/usr/local/bin:$(PATH)
GO := go
PROTOC ?= protoc
GRAFANA_URL ?= http://localhost:24300
TRIPGOCTL ?= $(if $(wildcard $(HOME)/.local/bin/tripgoctl),$(HOME)/.local/bin/tripgoctl,tripgoctl)

.PHONY: generate build test test-integration lint environment migrate migrate-down run grafana-lr4
generate:
	$(GO) tool oapi-codegen -config oapi-codegen.yaml contracts/openapi/trip-service.openapi.yaml
	$(GO) generate ./...
	@mkdir -p internal/generated bin
	$(GO) build -o bin/protoc-gen-go google.golang.org/protobuf/cmd/protoc-gen-go
	$(GO) build -o bin/protoc-gen-go-grpc google.golang.org/grpc/cmd/protoc-gen-go-grpc
	$(PROTOC) -I contracts/proto --plugin=protoc-gen-go=bin/protoc-gen-go --plugin=protoc-gen-go-grpc=bin/protoc-gen-go-grpc --go_out=internal/generated --go_opt=paths=source_relative \
		--go_opt=Mpush/v1/push.proto=github.com/TheJCN/Avito-Course/internal/generated/push/v1 \
		--go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative \
		--go-grpc_opt=Mpush/v1/push.proto=github.com/TheJCN/Avito-Course/internal/generated/push/v1 \
		contracts/proto/trip/v1/trip_service.proto contracts/proto/push/v1/push.proto
build:
	$(GO) build ./...
test:
	$(GO) test -race -cover ./...
test-integration:
	@test -f .env || { echo 'Файл .env не найден. Сначала выполните make environment.'; exit 1; }
	@set -a; . ./.env; $(GO) test -race -tags=integration ./... -count=1
lint:
	golangci-lint run ./...
environment:
	$(TRIPGOCTL) cluster start
	$(TRIPGOCTL) environment start
	@for name in GRPC_ADDR KAFKA_IO_TIMEOUT TRIP_EVENTS_TOPIC TRIP_COMMANDS_TOPIC TRIP_COMMANDS_DLQ_TOPIC CONSUMER_GROUP HTTP_READ_TIMEOUT HTTP_READ_HEADER_TIMEOUT HTTP_WRITE_TIMEOUT HTTP_IDLE_TIMEOUT IDEMPOTENCY_KEY_TTL; do \
		grep -q "^$$name=" .env || grep "^$$name=" .env.example >> .env; \
	done
	$(TRIPGOCTL) connect
run:
	@test -f .env || { echo 'Файл .env не найден. Сначала выполните make environment.'; exit 1; }
	@for name in GRPC_ADDR KAFKA_IO_TIMEOUT TRIP_EVENTS_TOPIC TRIP_COMMANDS_TOPIC TRIP_COMMANDS_DLQ_TOPIC CONSUMER_GROUP HTTP_READ_TIMEOUT HTTP_READ_HEADER_TIMEOUT HTTP_WRITE_TIMEOUT HTTP_IDLE_TIMEOUT IDEMPOTENCY_KEY_TTL; do \
		grep -q "^$$name=" .env || grep "^$$name=" .env.example >> .env; \
	done
	@mkdir -p bin
	@$(GO) build -o bin/trip-service ./cmd/trip-service
	@set -a; . ./.env; exec ./bin/trip-service
migrate:
	@test -f .env || { echo 'Файл .env не найден. Сначала выполните make environment.'; exit 1; }
	@for name in GRPC_ADDR KAFKA_IO_TIMEOUT TRIP_EVENTS_TOPIC TRIP_COMMANDS_TOPIC TRIP_COMMANDS_DLQ_TOPIC CONSUMER_GROUP HTTP_READ_TIMEOUT HTTP_READ_HEADER_TIMEOUT HTTP_WRITE_TIMEOUT HTTP_IDLE_TIMEOUT IDEMPOTENCY_KEY_TTL; do \
		grep -q "^$$name=" .env || grep "^$$name=" .env.example >> .env; \
	done
	@set -a; . ./.env; GOFLAGS='-tags=no_mysql,no_mssql,no_clickhouse,no_sqlite3,no_ydb,no_libsql,no_vertica' $(GO) tool goose -dir migrations postgres "$$DATABASE_URL" up
migrate-down:
	@test -f .env || { echo 'Файл .env не найден. Сначала выполните make environment.'; exit 1; }
	@set -a; . ./.env; GOFLAGS='-tags=no_mysql,no_mssql,no_clickhouse,no_sqlite3,no_ydb,no_libsql,no_vertica' $(GO) tool goose -dir migrations postgres "$$DATABASE_URL" down

grafana-lr4:
	@curl -fsS -X POST -H 'Content-Type: application/json' --data-binary @grafana/lr4-observability.json "$(GRAFANA_URL)/api/dashboards/db"
	@printf '\n'
