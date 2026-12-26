// Package store keeps users, sessions, the draft, revisions and the audit log
// in one SQLite file.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // The SQLite driver, without cgo.
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE, hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('viewer','editor','admin')),
  disabled INTEGER NOT NULL DEFAULT 0, must_change INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL, seen_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS draft (
  path TEXT PRIMARY KEY, content BLOB, base TEXT NOT NULL, author TEXT NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS blobs (hash TEXT PRIMARY KEY, content BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS revisions (
  id INTEGER PRIMARY KEY AUTOINCREMENT, created_at INTEGER NOT NULL, author TEXT NOT NULL,
  message TEXT NOT NULL, status TEXT NOT NULL, note TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS revision_files (
  revision_id INTEGER NOT NULL REFERENCES revisions(id) ON DELETE CASCADE,
  path TEXT NOT NULL, hash TEXT NOT NULL REFERENCES blobs(hash), PRIMARY KEY (revision_id, path));
CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, username TEXT NOT NULL, ip TEXT NOT NULL,
  action TEXT NOT NULL, detail TEXT NOT NULL);
INSERT OR IGNORE INTO meta VALUES ('draft_version', 1);
`

// Errors that callers handle.
var (
	ErrStale     = errors.New("someone else changed the draft, reload the page and try again")
	ErrLastAdmin = errors.New("at least one active admin must remain")
	ErrNotFound  = errors.New("not found")
)

// Session limits.
const (
	SessionMax  = 12 * time.Hour
	SessionIdle = 2 * time.Hour
)

// Store is the database.
type Store struct{ db *sql.DB }

// Open opens or creates the database. Only the owner may read it, because
// revisions contain the original configuration with its secrets.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := filepath.Abs(filepath.Join(dir, "promdraft.db"))
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	u := url.URL{Scheme: "file", Opaque: (&url.URL{Path: filepath.ToSlash(file)}).EscapedPath(),
		RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Key returns a random key that is created on first use.
func (s *Store) Key(name string) ([]byte, error) {
	b := make([]byte, 32)
	rand.Read(b)
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO meta VALUES (?, ?)`, name, b); err != nil {
		return nil, err
	}
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, name).Scan(&b)
	return b, err
}

// Hash identifies file content.
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// User is one account.
type User struct {
	ID         int64  `json:"id"`
	Username   string `json:"username"`
	Role       string `json:"role"`
	Disabled   bool   `json:"disabled"`
	MustChange bool   `json:"mustChange"`
	CreatedAt  int64  `json:"createdAt"`
	Hash       string `json:"-"`
}

const userCols = `id, username, role, disabled, must_change, created_at, hash`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	u := &User{}
	err := row.Scan(&u.ID, &u.Username, &u.Role, &u.Disabled, &u.MustChange, &u.CreatedAt, &u.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// CountUsers returns the number of accounts.
func (s *Store) CountUsers() (n int, err error) {
	err = s.db.QueryRow(`SELECT count(*) FROM users`).Scan(&n)
	return
}

// Users lists the accounts.
func (s *Store) Users() ([]*User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserByName finds an account.
func (s *Store) UserByName(name string) (*User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username = ?`, name))
}

// CreateUser adds an account. With first set, it works only while no account
// exists, so two people cannot both finish the setup.
func (s *Store) CreateUser(name, hash, role string, mustChange, first bool) error {
	q := `INSERT INTO users (username, hash, role, must_change, created_at) SELECT ?, ?, ?, ?, ?`
	if first {
		q += ` WHERE NOT EXISTS (SELECT 1 FROM users)`
	}
	res, err := s.db.Exec(q, name, hash, role, mustChange, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("the setup is already done")
	}
	return nil
}

func (s *Store) tx(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateUser changes the role and state, and ends the user's sessions.
func (s *Store) UpdateUser(id int64, role string, disabled bool) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET role = ?, disabled = ? WHERE id = ?`, role, disabled, id)
		if err != nil {
			return err
		}
		return s.afterUserChange(tx, res, id)
	})
}

// DeleteUser removes an account.
func (s *Store) DeleteUser(id int64) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM users WHERE id = ?`, id)
		if err != nil {
			return err
		}
		return s.afterUserChange(tx, res, id)
	})
}

func (s *Store) afterUserChange(tx *sql.Tx, res sql.Result, id int64) error {
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	var admins int
	if err := tx.QueryRow(`SELECT count(*) FROM users WHERE role = 'admin' AND disabled = 0`).Scan(&admins); err != nil {
		return err
	}
	if admins == 0 {
		return ErrLastAdmin
	}
	_, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
	return err
}

// SetPassword stores a new hash and ends every session of the user.
func (s *Store) SetPassword(id int64, hash string, mustChange bool) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET hash = ?, must_change = ? WHERE id = ?`, hash, mustChange, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
		return err
	})
}

// AddSession stores a session and removes old ones.
func (s *Store) AddSession(tokenHash string, userID int64) error {
	now := time.Now()
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE created_at < ? OR seen_at < ?`,
		now.Add(-SessionMax).Unix(), now.Add(-SessionIdle).Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO sessions VALUES (?, ?, ?, ?)`, tokenHash, userID, now.Unix(), now.Unix())
	return err
}

// SessionUser returns the user of a live session.
func (s *Store) SessionUser(tokenHash string) (*User, error) {
	now := time.Now()
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE disabled = 0 AND id =
		(SELECT user_id FROM sessions WHERE token_hash = ? AND created_at >= ? AND seen_at >= ?)`,
		tokenHash, now.Add(-SessionMax).Unix(), now.Add(-SessionIdle).Unix()))
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`UPDATE sessions SET seen_at = ? WHERE token_hash = ? AND seen_at < ?`,
		now.Unix(), tokenHash, now.Add(-time.Minute).Unix())
	return u, err
}

// DeleteSession ends one session.
func (s *Store) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DraftFile is one changed file. Content is nil when the draft deletes it.
type DraftFile struct {
	Path      string
	Content   []byte
	Base      string // Hash of the live file that the change started from.
	Author    string
	UpdatedAt int64
}

// Draft returns the shared draft and its version.
func (s *Store) Draft() (version int64, files map[string]DraftFile, err error) {
	files = map[string]DraftFile{}
	err = s.tx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT value FROM meta WHERE key = 'draft_version'`).Scan(&version); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT path, content IS NULL, coalesce(content, x''), base, author, updated_at FROM draft`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, deleted := DraftFile{}, false
			if err := rows.Scan(&f.Path, &deleted, &f.Content, &f.Base, &f.Author, &f.UpdatedAt); err != nil {
				return err
			}
			if deleted {
				f.Content = nil
			} else if f.Content == nil {
				f.Content = []byte{}
			}
			files[f.Path] = f
		}
		return rows.Err()
	})
	return
}

// SaveDraft stores and removes draft files, when the version still matches.
func (s *Store) SaveDraft(version int64, put []DraftFile, drop []string) error {
	return s.tx(func(tx *sql.Tx) error {
		if err := bump(tx, version); err != nil {
			return err
		}
		for _, f := range put {
			var content any
			if f.Content != nil {
				content = f.Content
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO draft VALUES (?, ?, ?, ?, ?)`,
				f.Path, content, f.Base, f.Author, time.Now().Unix()); err != nil {
				return err
			}
		}
		for _, p := range drop {
			if _, err := tx.Exec(`DELETE FROM draft WHERE path = ?`, p); err != nil {
				return err
			}
		}
		return nil
	})
}

func bump(tx *sql.Tx, version int64) error {
	res, err := tx.Exec(`UPDATE meta SET value = value + 1 WHERE key = 'draft_version' AND value = ?`, version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStale
	}
	return nil
}

// Revision statuses.
const (
	StatusPending   = "pending"   // Files are being written right now.
	StatusPublished = "published" // Prometheus accepted it.
	StatusBaseline  = "baseline"  // Found on disk, not made by PromDraft.
	StatusFailed    = "failed"    // Rolled back.
)

// Revision is one saved state of all managed files.
type Revision struct {
	ID        int64  `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	Author    string `json:"author"`
	Message   string `json:"message"`
	Status    string `json:"status"`
	Note      string `json:"note"`
}

// AddRevision stores a state.
func (s *Store) AddRevision(author, message, status string, files map[string][]byte) (id int64, err error) {
	err = s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO revisions (created_at, author, message, status) VALUES (?, ?, ?, ?)`,
			time.Now().Unix(), author, message, status)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for p, body := range files {
			if body == nil {
				body = []byte{}
			}
			h := Hash(body)
			if _, err := tx.Exec(`INSERT OR IGNORE INTO blobs VALUES (?, ?)`, h, body); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO revision_files VALUES (?, ?, ?)`, id, p, h); err != nil {
				return err
			}
		}
		return nil
	})
	return
}

// FinishRevision records how publishing ended. A published revision clears the
// draft in the same transaction.
func (s *Store) FinishRevision(id int64, status, note string, draftVersion int64) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE revisions SET status = ?, note = ? WHERE id = ?`, status, note, id); err != nil {
			return err
		}
		if status != StatusPublished {
			return nil
		}
		if err := bump(tx, draftVersion); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM draft`)
		return err
	})
}

// Revisions lists the newest revisions.
func (s *Store) Revisions(limit int) ([]Revision, error) {
	rows, err := s.db.Query(`SELECT id, created_at, author, message, status, note FROM revisions ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Revision{}
	for rows.Next() {
		r := Revision{}
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.Author, &r.Message, &r.Status, &r.Note); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RevisionFiles returns the content of a revision.
func (s *Store) RevisionFiles(id int64) (map[string][]byte, error) {
	rows, err := s.db.Query(`SELECT path, content FROM revision_files JOIN blobs USING (hash) WHERE revision_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var p string
		b := []byte{}
		if err := rows.Scan(&p, &b); err != nil {
			return nil, err
		}
		out[p] = b
	}
	if len(out) == 0 && rows.Err() == nil {
		return nil, ErrNotFound
	}
	return out, rows.Err()
}

// Event is one line of the audit log.
type Event struct {
	ID       int64  `json:"id"`
	At       int64  `json:"at"`
	Username string `json:"username"`
	IP       string `json:"ip"`
	Action   string `json:"action"`
	Detail   string `json:"detail"`
}

// Log adds an audit event.
func (s *Store) Log(username, ip, action, detail string) error {
	_, err := s.db.Exec(`INSERT INTO audit (at, username, ip, action, detail) VALUES (?, ?, ?, ?, ?)`,
		time.Now().Unix(), username, ip, action, detail)
	return err
}

// Audit lists events before an id, newest first.
func (s *Store) Audit(before int64, limit int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id, at, username, ip, action, detail FROM audit WHERE id < ? ORDER BY id DESC LIMIT ?`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		e := Event{}
		if err := rows.Scan(&e.ID, &e.At, &e.Username, &e.IP, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
