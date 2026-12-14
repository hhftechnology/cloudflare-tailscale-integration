package manager

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func uid() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func derive(key []byte, purpose string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("cti/v1/" + purpose))
	return h.Sum(nil)
}

type store struct {
	db   *sql.DB
	seal cipher.AEAD
}

func newStore(db *sql.DB, key []byte) (*store, error) {
	if len(key) != 32 {
		return nil, errors.New("require 32 byte key")
	}
	block, err := aes.NewCipher(derive(key, "documents"))
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	s := &store{db, a}
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version > 1 {
		return nil, errors.New("newer database version; restore the matching release")
	}
	if _, err = db.Exec(`BEGIN IMMEDIATE;
 CREATE TABLE IF NOT EXISTS manager_state(name TEXT PRIMARY KEY,value BLOB NOT NULL);
 PRAGMA user_version = 1;
 COMMIT;`); err != nil {
		return nil, err
	}
	var expected string
	err = s.get("key-check", &expected)
	if errors.Is(err, sql.ErrNoRows) && version == 0 {
		return s, s.put("key-check", "v1")
	}
	if err != nil || expected != "v1" {
		return nil, errors.New("cannot unlock gateway database; restore the matching master key")
	}
	return s, nil
}
func (s *store) get(name string, out any) error {
	var value []byte
	if err := s.db.QueryRow("SELECT value FROM manager_state WHERE name=?", name).Scan(&value); err != nil {
		return err
	}
	data, err := s.seal.Open(nil, nil, value, []byte(name))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func (s *store) put(name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO manager_state(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value", name, s.seal.Seal(nil, nil, raw, []byte(name)))
	return err
}
