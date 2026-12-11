param(
    [Parameter(Position = 0, Mandatory = $true)]
    [ValidateSet("migrate-up", "migrate-down", "migrate-version", "migrate-new", "sqlc", "buf-lint", "buf-breaking", "generate", "keys", "test", "test-race", "build", "run-wallet", "run-auth", "run-gateway", "run-eventlog", "run-notification")]
    [string]$Task,

    [string]$Service = "wallet",
    [string]$Name,
    [string]$DbUrl = "postgres://payments:payments@localhost:5432/$Service`?sslmode=disable",
    [string]$WalletTestDbUrl = "postgres://payments:payments@localhost:5432/wallet`?sslmode=disable",
    [string]$AuthTestDbUrl = "postgres://payments:payments@localhost:5432/auth`?sslmode=disable",
    [string]$TestRedisUrl = "redis://localhost:6379/1",
    [string]$TestNatsUrl = "nats://localhost:4222"
)

$ErrorActionPreference = "Stop"
$MigrationsDir = "db/$Service/migrations"
$Version = (git describe --tags --always --dirty 2>$null)
if (-not $Version) { $Version = "dev" }

switch ($Task) {
    "migrate-up" {
        migrate -path $MigrationsDir -database $DbUrl up
    }
    "migrate-down" {
        migrate -path $MigrationsDir -database $DbUrl down 1
    }
    "migrate-version" {
        migrate -path $MigrationsDir -database $DbUrl version
    }
    "migrate-new" {
        if (-not $Name) {
            throw "Name is required, e.g. .\scripts\dev.ps1 migrate-new -Name add_users"
        }
        migrate create -ext sql -dir $MigrationsDir -seq $Name
    }
    "sqlc" {
        if (Get-Command sqlc -ErrorAction SilentlyContinue) {
            sqlc generate
        } else {
            docker run --rm -v "${PWD}:/src" -w /src sqlc/sqlc generate
        }
    }
    "buf-lint" {
        if (Get-Command buf -ErrorAction SilentlyContinue) {
            buf lint
        } else {
            docker run --rm -v "${PWD}:/workspace" -w /workspace bufbuild/buf lint
        }
    }
    "buf-breaking" {
        if (Get-Command buf -ErrorAction SilentlyContinue) {
            buf breaking --against '.git#branch=main'
        } else {
            docker run --rm -v "${PWD}:/workspace" -w /workspace bufbuild/buf breaking --against '.git#branch=main'
        }
    }
    "generate" {
        & $PSCommandPath sqlc
        if (Get-Command buf -ErrorAction SilentlyContinue) {
            buf generate
        } else {
            docker run --rm -v "${PWD}:/workspace" -w /workspace bufbuild/buf generate
        }
    }
    "keys" {
        go run ./scripts/genkeys.go
    }
    "test" {
        $env:WALLET_TEST_DATABASE_URL = $WalletTestDbUrl
        $env:AUTH_TEST_DATABASE_URL = $AuthTestDbUrl
        $env:GATEWAY_TEST_REDIS_URL = $TestRedisUrl
        $env:NATS_TEST_URL = $TestNatsUrl
        go test -v ./...
    }
    "test-race" {
        $env:WALLET_TEST_DATABASE_URL = $WalletTestDbUrl
        $env:AUTH_TEST_DATABASE_URL = $AuthTestDbUrl
        $env:GATEWAY_TEST_REDIS_URL = $TestRedisUrl
        $env:NATS_TEST_URL = $TestNatsUrl
        go test -race -count=1 -v ./...
    }
    "build" {
        New-Item -ItemType Directory -Force -Path bin | Out-Null
        go build -ldflags "-X main.version=$Version" -o "bin/$Service.exe" "./cmd/$Service"
    }
    "run-wallet" {
        $env:WALLET_DATABASE_URL = $DbUrl
        $env:WALLET_JWT_PUBLIC_KEY_FILE = "secrets/jwt_public.pem"
        go run -ldflags "-X main.version=$Version" ./cmd/wallet
    }
    "run-auth" {
        $env:AUTH_DATABASE_URL = "postgres://payments:payments@localhost:5432/auth?sslmode=disable"
        go run -ldflags "-X main.version=$Version" ./cmd/auth
    }
    "run-gateway" {
        $env:GATEWAY_JWT_PUBLIC_KEY_FILE = "secrets/jwt_public.pem"
        go run -ldflags "-X main.version=$Version" ./cmd/gateway
    }
    "run-eventlog" {
        go run ./cmd/eventlog
    }
    "run-notification" {
        $env:NOTIFICATION_DATABASE_URL = "postgres://payments:payments@localhost:5432/notification?sslmode=disable"
        go run -ldflags "-X main.version=$Version" ./cmd/notification
    }
}
