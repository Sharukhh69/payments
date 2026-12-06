SERVICE ?= wallet
MIGRATIONS_DIR ?= db/$(SERVICE)/migrations
DB_URL ?= postgres://payments:payments@localhost:5432/$(SERVICE)?sslmode=disable

.PHONY: migrate-up migrate-down migrate-version migrate-new sqlc test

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

test:
	go test -v ./...
