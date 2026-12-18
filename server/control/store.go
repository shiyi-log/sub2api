package control

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record changed or already exists")
)

type Record struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Scope     string          `json:"scope,omitempty"`
	Key       string          `json:"key,omitempty"`
	Data      json.RawMessage `json:"data"`
	Secret    []byte          `json:"-"`
	Version   int64           `json:"version"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type Store struct {
	db                 *sql.DB
	aead               cipher.AEAD
	lockSlots          chan struct{}
	billingSnapshotKey []byte
}

func NewStore(db *sql.DB, key []byte) (*Store, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if len(key) != 32 {
		return nil, errors.New("manager encryption key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	poolSize := db.Stats().MaxOpenConnections
	lockSlots := 8
	if poolSize > 0 {
		lockSlots = min(lockSlots, poolSize-1)
	}
	// 分页快照使用管理台独立派生的签名密钥，以便多实例和重启后继续核对。
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("sub2api-manager:billing-snapshot:v1"))
	return &Store{db: db, aead: aead, lockSlots: make(chan struct{}, lockSlots), billingSnapshotKey: mac.Sum(nil)}, nil
}

func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *Store) seal(record Record) []byte {
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	return s.aead.Seal(nonce, nonce, record.Secret, recordAAD(record))
}

func recordAAD(record Record) []byte {
	return []byte("sub2api-manager:secret:v1\x00" + record.Kind + "\x00" + record.ID)
}

// OpenSecret decrypts the secret in a result returned by the Store.
func (s *Store) OpenSecret(record Record) ([]byte, error) {
	if len(record.Secret) == 0 {
		return nil, nil
	}
	nonceSize := s.aead.NonceSize()
	if len(record.Secret) < nonceSize+s.aead.Overhead() {
		return nil, errors.New("invalid encrypted credential")
	}
	plain, err := s.aead.Open(nil, record.Secret[:nonceSize], record.Secret[nonceSize:], recordAAD(record))
	if err != nil {
		return nil, errors.New("could not decrypt credential")
	}
	return plain, nil
}

func randomID(size int) string {
	data := make([]byte, size)
	rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data)
}

func scanRecord(row interface{ Scan(...any) error }) (record Record, err error) {
	err = row.Scan(&record.ID, &record.Kind, &record.Scope, &record.Key, &record.Data,
		&record.Secret, &record.Version, &record.CreatedAt, &record.UpdatedAt)
	return record, classifyStoreError(err)
}

func classifyStoreError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var sqlError interface{ SQLState() string }
	if errors.As(err, &sqlError) && sqlError.SQLState() == "23505" {
		return ErrConflict
	}
	return err
}

const recordColumns = `id, kind, scope, external_key, data, secret, version, created_at, updated_at`

func validateRecord(record *Record) error {
	if len(record.Data) == 0 {
		record.Data = json.RawMessage("{}")
	}
	if record.Kind == "" || strings.ContainsRune(record.Kind, 0) ||
		strings.ContainsRune(record.ID, 0) || !json.Valid(record.Data) {
		return errors.New("invalid record")
	}
	return nil
}

func (s *Store) Insert(ctx context.Context, record Record) (Record, error) {
	if record.ID == "" {
		record.ID = randomID(18)
	}
	if err := validateRecord(&record); err != nil {
		return Record{}, err
	}
	var encrypted []byte
	if len(record.Secret) > 0 {
		encrypted = s.seal(record)
	}
	return scanRecord(s.db.QueryRowContext(ctx, `
		INSERT INTO manager_records (id, kind, scope, external_key, data, secret)
		VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING `+recordColumns,
		record.ID, record.Kind, record.Scope, record.Key, record.Data, encrypted))
}

func (s *Store) Get(ctx context.Context, kind, id string) (Record, error) {
	return scanRecord(s.db.QueryRowContext(ctx, `SELECT `+recordColumns+`
		FROM manager_records WHERE kind=$1 AND id=$2`, kind, id))
}

func (s *Store) GetByKey(ctx context.Context, kind, scope, key string) (Record, error) {
	if key == "" {
		return Record{}, ErrNotFound
	}
	return scanRecord(s.db.QueryRowContext(ctx, `SELECT `+recordColumns+`
		FROM manager_records WHERE kind=$1 AND scope=$2 AND external_key=$3`, kind, scope, key))
}

func (s *Store) List(ctx context.Context, kind, scope string) ([]Record, error) {
	const listQuery = `SELECT ` + recordColumns + ` FROM manager_records WHERE kind=$1`
	const order = ` ORDER BY created_at DESC, id DESC`
	var (
		rows *sql.Rows
		err  error
	)
	if scope == "" {
		rows, err = s.db.QueryContext(ctx, listQuery+order, kind)
	} else {
		rows, err = s.db.QueryContext(ctx, listQuery+` AND scope=$2`+order, kind, scope)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]Record, 0)
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// Update uses Record.Version for optimistic concurrency. A nil Secret preserves
// the credential, an empty non-nil Secret clears it, and other values replace it.
func (s *Store) Update(ctx context.Context, record Record) (Record, error) {
	if err := validateRecord(&record); err != nil {
		return Record{}, err
	}
	var encrypted []byte
	if len(record.Secret) > 0 {
		encrypted = s.seal(record)
	}
	result, err := scanRecord(s.db.QueryRowContext(ctx, `
		UPDATE manager_records
		SET scope=$3, external_key=$4, data=$5,
		    secret=CASE WHEN $6::boolean THEN $7::bytea ELSE secret END,
		    version=version+1, updated_at=now()
		WHERE kind=$1 AND id=$2 AND version=$8 RETURNING `+recordColumns,
		record.Kind, record.ID, record.Scope, record.Key, record.Data, record.Secret != nil, encrypted, record.Version))
	if errors.Is(err, ErrNotFound) {
		err = ErrConflict
	}
	return result, err
}

func (s *Store) Delete(ctx context.Context, kind, id string, version int64) error {
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM manager_records WHERE kind=$1 AND id=$2 AND version=$3`, kind, id, version)
	if err != nil {
		return err
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if removed == 0 {
		return ErrConflict
	}
	return nil
}

// WithLock serializes a bounded operation across running processes. run uses
// a different database connection. An open transaction releases the lock on
// cancellation even if the caller disappears without cleanup.
func (s *Store) WithLock(ctx context.Context, key string, run func() error) error {
	return s.withLocks(ctx, []string{key}, run)
}

// withLocks acquires locks in caller-provided order from one transaction. A
// failed attempt frees both the database connection and lock slot before
// sleeping. This leaves capacity for the current holder to complete its work.
func (s *Store) withLocks(ctx context.Context, keys []string, run func() error) error {
	if cap(s.lockSlots) == 0 {
		return errors.New("advisory locks require at least two database connections")
	}
	backoff := 20 * time.Millisecond
	for {
		select {
		case s.lockSlots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		busy, err := func() (bool, error) {
			defer func() { <-s.lockSlots }()
			return s.tryLocked(ctx, keys, run)
		}()
		if err != nil || !busy {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
			backoff = min(backoff*2, 250*time.Millisecond)
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

func (s *Store) tryLocked(ctx context.Context, keys []string, run func() error) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, key := range keys {
		var acquired bool
		err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`,
			"sub2api-manager:"+key).Scan(&acquired)
		if err != nil {
			return false, err
		}
		if !acquired {
			return true, nil
		}
	}
	if err = run(); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sub2api-manager:migrate', 0))`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS manager_schema_migrations (
			version integer PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return err
	}
	for i, steps := range storeMigrations {
		version := i + 1
		var applied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		    SELECT 1 FROM manager_schema_migrations WHERE version=$1)`, version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		for _, step := range steps {
			if _, err = tx.ExecContext(ctx, step); err != nil {
				return fmt.Errorf("migration %d: %w", version, err)
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO manager_schema_migrations (version) VALUES ($1)`, version); err != nil {
			return err
		}
	}
	return tx.Commit()
}

var storeMigrations = [][]string{{
	`CREATE TABLE manager_records (
		id text PRIMARY KEY, kind text NOT NULL, scope text NOT NULL DEFAULT '',
		external_key text NOT NULL DEFAULT '', data jsonb NOT NULL DEFAULT '{}', secret bytea,
		version bigint NOT NULL DEFAULT 1, created_at timestamptz NOT NULL DEFAULT now(),
		updated_at timestamptz NOT NULL DEFAULT now()
	)`,
	`CREATE UNIQUE INDEX manager_records_external_key
		ON manager_records (kind, scope, external_key) WHERE external_key <> ''`,
	`CREATE INDEX manager_records_listing ON manager_records (kind, scope, created_at DESC, id DESC)`,
	`CREATE TABLE manager_admin (
		id integer PRIMARY KEY CHECK (id=1), username text NOT NULL, password_hash bytea NOT NULL, salt bytea NOT NULL
	)`,
	`CREATE TABLE manager_sessions (
		token_hash bytea PRIMARY KEY, expires_at timestamptz NOT NULL
	)`,
	`CREATE INDEX manager_sessions_expiry ON manager_sessions (expires_at)`,
}, {
	`CREATE TABLE manager_billing_records (
		site_id text NOT NULL, credential_hash text NOT NULL, id bigint NOT NULL CHECK (id > 0),
		created_at timestamptz NOT NULL, item jsonb NOT NULL, marker text NOT NULL DEFAULT '',
		visible boolean NOT NULL DEFAULT true,
		PRIMARY KEY (site_id, credential_hash, id)
	)`,
	`CREATE INDEX manager_billing_records_range
		ON manager_billing_records (site_id, credential_hash, created_at DESC, id DESC)`,
}}
