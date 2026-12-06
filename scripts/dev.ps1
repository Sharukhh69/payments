param(
    [Parameter(Position = 0, Mandatory = $true)]
    [ValidateSet("migrate-up", "migrate-down", "migrate-version", "migrate-new", "sqlc", "test", "run")]
    [string]$Task,

    [string]$Service = "wallet",
    [string]$Name,
    [string]$DbUrl = "postgres://payments:payments@localhost:5432/$Service`?sslmode=disable",
    [string]$TestDbUrl = "postgres://payments:payments@localhost:5432/$Service`?sslmode=disable"
)

$ErrorActionPreference = "Stop"
$MigrationsDir = "db/$Service/migrations"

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
    "test" {
        $env:WALLET_TEST_DATABASE_URL = $TestDbUrl
        go test -v ./...
    }
    "run" {
        $env:WALLET_DATABASE_URL = $DbUrl
        go run ./cmd/wallet
    }
}
