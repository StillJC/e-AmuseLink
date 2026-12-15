package main

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sort"
	"strings"
)

// The schema of every service, applied in name order (core first) to a new database.
//
//go:embed services/*/sql/schema.sql
var schemaFiles embed.FS

// createDatabaseIfMissing makes the SQLite database file 'dataSource' with every service's tables when no such file
// exists. An existing file is never opened here or changed: its schema stays the operator's to update.
func createDatabaseIfMissing(driver string, dataSource string) error {
	if driver != "sqlite" || dataSource == "" || strings.HasPrefix(dataSource, ":memory:") ||
		strings.HasPrefix(dataSource, "file:") {
		return nil
	}

	if _, err := os.Stat(dataSource); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Built beside the target under another name, then linked into place: an existing database, even one made in the
	// meantime, is never replaced.
	building := fmt.Sprintf("%s.new-%d", dataSource, os.Getpid())
	os.Remove(building)
	defer os.Remove(building)

	if err := applySchemas(building); err != nil {
		return fmt.Errorf("creating database %s: %w", dataSource, err)
	}

	if err := os.Link(building, dataSource); err != nil {
		return fmt.Errorf("creating database %s: %w", dataSource, err)
	}

	log.Printf("created database %s", dataSource)
	return nil
}

func applySchemas(path string) error {
	names, err := fs.Glob(schemaFiles, "services/*/sql/schema.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, name := range names {
		text, err := schemaFiles.ReadFile(name)
		if err != nil {
			return err
		}

		if _, err := tx.Exec(string(text)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	return db.Close()
}
