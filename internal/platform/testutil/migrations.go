package testutil

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RepoRoot walks up from the current working directory until go.mod is found.
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found walking up from %s", dir)
		}
		dir = parent
	}
}

// ApplyMigrations executes all *.up.sql migration files for service in
// lexicographical order against dsn.
func ApplyMigrations(ctx context.Context, dsn, service string) error {
	root, err := RepoRoot()
	if err != nil {
		return err
	}

	migDir := filepath.Join(root, "db", service, "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		return fmt.Errorf("read migrations dir %s: %w", migDir, err)
	}

	var upFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".up.sql") {
			upFiles = append(upFiles, e.Name())
		}
	}
	sort.Strings(upFiles)
	if len(upFiles) == 0 {
		return fmt.Errorf("no .up.sql migrations found in %s", migDir)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect %s for migrations: %w", service, err)
	}
	defer func() { _ = conn.Close(ctx) }()

	for _, name := range upFiles {
		raw, err := os.ReadFile(filepath.Join(migDir, name))
		if err != nil {
			return fmt.Errorf("read migration %s/%s: %w", service, name, err)
		}
		if _, err := conn.Exec(ctx, string(raw)); err != nil {
			return fmt.Errorf("exec migration %s/%s: %w", service, name, err)
		}
	}
	return nil
}
