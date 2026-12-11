package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zaiwuli/loom-sorter/internal/id"
	_ "modernc.org/sqlite"
)

// Store manages the SQLite database (WAL read/write split), secret sealing, and JSONL journals.
type Store struct {
	dataDir string
	dbPath  string
	writeDB *sql.DB
	readDB  *sql.DB
	key     []byte
	writeMu sync.Mutex
}

// Open initializes the SQLite database in dataDir, backs up prior to schema migrations, and loads the sealing key.
func Open(dataDir, envSecretKey string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "journal"), 0o755); err != nil {
		return nil, fmt.Errorf("create journal dir: %w", err)
	}

	key, err := loadOrCreateKey(dataDir, envSecretKey)
	if err != nil {
		return nil, err
	}

	dbPath := filepath.Join(dataDir, "sorter.db")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(8000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)", filepath.ToSlash(dbPath))

	wdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open write db: %w", err)
	}
	wdb.SetMaxOpenConns(1)
	wdb.SetMaxIdleConns(1)

	rdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = wdb.Close()
		return nil, fmt.Errorf("open read db: %w", err)
	}
	rdb.SetMaxOpenConns(6)
	rdb.SetMaxIdleConns(4)

	s := &Store{
		dataDir: dataDir,
		dbPath:  dbPath,
		writeDB: wdb,
		readDB:  rdb,
		key:     key,
	}
	if err := s.migrate(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes both read and write database connections.
func (s *Store) Close() error {
	var err1, err2 error
	if s.readDB != nil {
		err1 = s.readDB.Close()
	}
	if s.writeDB != nil {
		err2 = s.writeDB.Close()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// DataDir returns the configured data directory path.
func (s *Store) DataDir() string { return s.dataDir }

// WriteDB returns the serialized writer DB (internal use).
func (s *Store) WriteDB() *sql.DB { return s.writeDB }

// ReadDB returns the concurrent reader DB (internal use).
func (s *Store) ReadDB() *sql.DB { return s.readDB }

func loadOrCreateKey(dataDir, envKey string) ([]byte, error) {
	if strings.TrimSpace(envKey) != "" {
		sum := sha256.Sum256([]byte(envKey))
		return sum[:], nil
	}
	for _, name := range []string{"sorter.key", "secret.key"} {
		if raw, err := os.ReadFile(filepath.Join(dataDir, name)); err == nil && len(raw) >= 32 {
			sum := sha256.Sum256(raw)
			return sum[:], nil
		}
	}
	keyPath := filepath.Join(dataDir, "sorter.key")
	buf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, fmt.Errorf("generate secret key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf)
	if err := os.WriteFile(keyPath, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	sum := sha256.Sum256([]byte(encoded))
	return sum[:], nil
}

// Seal encrypts plaintext using AES-256-GCM and returns a versioned base64 token.
func (s *Store) Seal(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

// Unseal decrypts an AES-256-GCM sealed value.
func (s *Store) Unseal(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !strings.HasPrefix(sealed, "enc:v1:") {
		return "", errors.New("unsupported sealed format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "enc:v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	pt, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// GetKV reads a raw value from kv_settings.
func (s *Store) GetKV(key string) (string, bool, error) {
	var val string
	err := s.readDB.QueryRow(`SELECT value FROM kv_settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// SetKV writes a raw value into kv_settings.
func (s *Store) SetKV(key, val string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(
		`INSERT INTO kv_settings(key, value, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, val, id.NowUTC(),
	)
	return err
}

// DeleteKV removes a key from kv_settings.
func (s *Store) DeleteKV(key string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM kv_settings WHERE key = ?`, key)
	return err
}

// GetJSON unmarshals a JSON value stored in kv_settings.
func (s *Store) GetJSON(key string, dst any) (bool, error) {
	raw, ok, err := s.GetKV(key)
	if err != nil || !ok {
		return ok, err
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return true, err
	}
	return true, nil
}

// SetJSON marshals and persists a JSON value into kv_settings.
func (s *Store) SetJSON(key string, src any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return s.SetKV(key, string(b))
}

// backupBeforeMigration creates a WAL-consistent SQLite backup via VACUUM INTO before applying forward migrations (S-DM-05).
func (s *Store) backupBeforeMigration(fromVer, toVer int) error {
	info, err := os.Stat(s.dbPath)
	if err != nil || info.Size() == 0 {
		return nil
	}
	backupDir := filepath.Join(s.dataDir, "backups")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	name := fmt.Sprintf("sorter-v%d-to-v%d-%s.db", fromVer, toVer, id.NewULID())
	dstPath := filepath.Join(backupDir, name)
	escaped := strings.ReplaceAll(filepath.ToSlash(dstPath), "'", "''")
	if _, err := s.writeDB.Exec(fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("vacuum backup failed: %w", err)
	}
	_ = os.Chmod(dstPath, 0o600)
	return nil
}
