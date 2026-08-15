package shortcuts

import (
	"database/sql"
	"log"
	"sync"

	"github.com/azuredrive/aether/backend/config"

	// Pure Go, and already the module's only dependency — the memory store uses
	// the same driver, so this database costs nothing new to build or ship.
	_ "modernc.org/sqlite"
)

// A database of its own, not a table in memory.db.
//
// memory.db is the user's: their name, their contacts, what they have told
// Aether. The README promises that deleting it resets Aether completely, and
// that promise is easier to keep when shipped reference data is not mixed into
// it. This one is disposable — delete it and the next run rebuilds it from the
// seed.

const schema = `
CREATE TABLE IF NOT EXISTS shortcut_commands (
    platform  TEXT NOT NULL,
    keys      TEXT NOT NULL,
    does      TEXT NOT NULL,
    category  TEXT NOT NULL,
    PRIMARY KEY (platform, keys)
);
CREATE INDEX IF NOT EXISTS idx_shortcuts_platform ON shortcut_commands (platform);

CREATE TABLE IF NOT EXISTS seed_meta (
    id      INTEGER PRIMARY KEY CHECK (id = 1),
    version INTEGER NOT NULL
);
`

// Store is the shortcut_commands database.
type Store struct {
	mu sync.Mutex
	db *sql.DB
}

// Open opens the database at path, creating and seeding it if needed.
//
// An empty path uses the default location beside the memory database.
func Open(path string) (*Store, error) {
	if path == "" {
		p, err := config.ShortcutDBPath()
		if err != nil {
			return nil, err
		}
		path = p
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection, matching the memory store: the mutex already serialises
	// access, and a pool would let SQLite see concurrent writers.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}

	store := &Store{db: db}
	if err := store.seedIfStale(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

// seedIfStale rewrites the table when the database predates the shipped seed.
//
// Version-checked rather than seeded once: a user who upgrades would otherwise
// keep whatever the first run wrote forever, and a shortcut corrected in a
// later release would never reach them.
func (s *Store) seedIfStale() error {
	var have int
	err := s.db.QueryRow(`SELECT version FROM seed_meta WHERE id = 1`).Scan(&have)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && have >= SeedVersion {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Replaced wholesale rather than merged. A row deleted from the seed
	// because it was wrong has to disappear here too, and an upsert would leave
	// it in place forever.
	if _, err := tx.Exec(`DELETE FROM shortcut_commands`); err != nil {
		return err
	}
	insert, err := tx.Prepare(
		`INSERT INTO shortcut_commands (platform, keys, does, category) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	for _, sc := range seed {
		if _, err := insert.Exec(sc.Platform, sc.Keys, sc.Does, sc.Category); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO seed_meta (id, version) VALUES (1, ?)
		 ON CONFLICT(id) DO UPDATE SET version = excluded.version`, SeedVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("[aether] seeded %d shortcuts (v%d)", len(seed), SeedVersion)
	return nil
}

// ForPlatform returns every shortcut stored for one platform.
func (s *Store) ForPlatform(platform string) []Shortcut {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.Query(
		`SELECT platform, keys, does, category FROM shortcut_commands WHERE platform = ?`,
		platform)
	if err != nil {
		log.Printf("[aether] could not read shortcuts: %v", err)
		return nil
	}
	defer rows.Close()

	var out []Shortcut
	for rows.Next() {
		var sc Shortcut
		if err := rows.Scan(&sc.Platform, &sc.Keys, &sc.Does, &sc.Category); err != nil {
			log.Printf("[aether] malformed shortcut row: %v", err)
			continue
		}
		out = append(out, sc)
	}
	return out
}

// Close releases the database.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.Close()
}
