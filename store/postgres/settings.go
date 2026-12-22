// Package postgres provides PostgreSQL-backed stores.
package postgres

import (
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"

	"github.com/fiumaralabs/lwm2m/store"
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed *.sql
var migrations embed.FS

// Settings stores tenant configuration in PostgreSQL.
type Settings struct{ db *sql.DB }

type envelope struct {
	Version uint64              `json:"version"`
	Value   store.SettingsValue `json:"value"`
}

// Open connects and applies pending migrations before returning a settings store.
func Open(dsn string) (*Settings, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Settings{db: db}, nil
}

func migrate(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize concurrent openers before checking which migrations exist.
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock(1852652072, 1)"); err != nil {
		return err
	}
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY)"); err != nil {
		return err
	}
	entries, err := migrations.ReadDir(".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		var applied bool
		if err = tx.QueryRow("SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)", entry.Name()).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		body, err := migrations.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		if _, err = tx.Exec(string(body)); err != nil {
			return fmt.Errorf("migration %s: %w", entry.Name(), err)
		}
		if _, err = tx.Exec("INSERT INTO schema_migrations(name) VALUES ($1)", entry.Name()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Close releases the database connections.
func (s *Settings) Close() error { return s.db.Close() }

func decode(body []byte) (store.SettingsValue, error) {
	var doc envelope
	if err := json.Unmarshal(body, &doc); err != nil {
		return store.SettingsValue{}, err
	}
	doc.Value.Version = doc.Version
	return doc.Value, nil
}

// Get returns an owned settings snapshot, or the default for a new tenant.
func (s *Settings) Get(tenant string) (store.SettingsValue, error) {
	var body []byte
	err := s.db.QueryRow("SELECT body FROM settings WHERE tenant=$1", tenant).Scan(&body)
	if err == sql.ErrNoRows {
		return store.DefaultSettings(), nil
	}
	if err != nil {
		return store.SettingsValue{}, err
	}
	return decode(body)
}

// Patch validates and atomically persists a conditional merge patch.
func (s *Settings) Patch(tenant string, patch []byte, match store.WebhookMatch) (store.SettingsValue, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return store.SettingsValue{}, err
	}
	defer tx.Rollback()
	initial := store.DefaultSettings()
	body, err := json.Marshal(envelope{Version: initial.Version, Value: initial})
	if err != nil {
		return store.SettingsValue{}, err
	}
	if _, err = tx.Exec("INSERT INTO settings (tenant,body) VALUES ($1,$2) ON CONFLICT DO NOTHING", tenant, body); err != nil {
		return store.SettingsValue{}, err
	}
	if err = tx.QueryRow("SELECT body FROM settings WHERE tenant=$1 FOR UPDATE", tenant).Scan(&body); err != nil {
		return store.SettingsValue{}, err
	}
	current, err := decode(body)
	if err != nil {
		return store.SettingsValue{}, err
	}
	next, err := store.ApplySettingsPatch(current, patch, match)
	if err != nil {
		return store.SettingsValue{}, err
	}
	body, err = json.Marshal(envelope{Version: next.Version, Value: next})
	if err != nil {
		return store.SettingsValue{}, err
	}
	if _, err = tx.Exec("UPDATE settings SET body=$2 WHERE tenant=$1", tenant, body); err != nil {
		return store.SettingsValue{}, err
	}
	if err = tx.Commit(); err != nil {
		return store.SettingsValue{}, err
	}
	return next, nil
}

var _ store.Settings = (*Settings)(nil)
