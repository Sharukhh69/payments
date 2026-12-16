SERVICE ?= wallet
MIGRATIONS_DIR ?= db/$(SERVICE)/migrations
DB_URL ?= postgres://payments:payments@localhost:5432/$(SERVICE)?sslmode=disable
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BASE_URL ?= http://localhost:8080
K6_VUS ?= 20
K6_DURATION ?= 30s

.PHONY: migrate-up migrate-down migrate-version migrate-new sqlc buf-lint buf-breaking generate keys test test-unit test-integration test-race loadtest build run-wallet run-auth run-gateway run-eventlog run-notification

migrate-up:
	migrate -path $(MIGRATIONS_DIR) -database "$(DB_URL)" up

migrate-down:
	migrate -path $(MIGRATIONS_DIR) -database "$(DB_URL)" down 1

migrate-version:
	migrate -path $(MIGRATIONS_DIR) -database "$(DB_URL)" version

migrate-new:
ifndef name
	$(error name is required, e.g. make migrate-new name=add_users)
endif
	migrate create -ext sql -dir $(MIGRATIONS_DIR) -seq $(name)

sqlc:
	sqlc generate

buf-lint:
	buf lint

buf-breaking:
	buf breaking --against '.git#branch=main'

generate: sqlc
	buf generate

keys:
	go run ./scripts/genkeys.go

test:
	go test -v ./...

test-unit:
	go test -short -v ./...

test-integration:
	go test -v -count=1 ./internal/integration/...

test-race:
	go test -race -count=1 -v ./...

loadtest:
	k6 run -e BASE_URL=$(BASE_URL) -e VUS=$(K6_VUS) -e DURATION=$(K6_DURATION) loadtest/payments.js

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/$(SERVICE) ./cmd/$(SERVICE)

run-wallet:
	WALLET_DATABASE_URL="$(DB_URL)" WALLET_JWT_PUBLIC_KEY_FILE="secrets/jwt_public.pem" go run -ldflags "-X main.version=$(VERSION)" ./cmd/wallet

run-auth:
	AUTH_DATABASE_URL="postgres://payments:payments@localhost:5432/auth?sslmode=disable" go run -ldflags "-X main.version=$(VERSION)" ./cmd/auth

run-gateway:
	GATEWAY_JWT_PUBLIC_KEY_FILE="secrets/jwt_public.pem" go run -ldflags "-X main.version=$(VERSION)" ./cmd/gateway

run-eventlog:
	go run ./cmd/eventlog

run-notification:
	NOTIFICATION_DATABASE_URL="postgres://payments:payments@localhost:5432/notification?sslmode=disable" go run -ldflags "-X main.version=$(VERSION)" ./cmd/notification
