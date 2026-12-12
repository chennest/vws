// Package store persists vws state: a plain JSON config for non-secret
// settings, the OS keyring for secrets, and an encrypted-at-rest sync cache.
package store

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"

	"vws/internal/api"
	"vws/internal/bwcrypto"
)

const (
	keyringService = "vws"
	entryClientSecret = "client_secret"
	entryTokens       = "tokens"
	entryUserKey      = "user_key"
)

// Config is the non-secret persisted state.
type Config struct {
	Server            string             `json:"server"`
	ClientID          string             `json:"client_id"`
	Email             string             `json:"email"`
	Kdf               bwcrypto.KdfParams `json:"kdf"`
	AllowInsecureHTTP bool               `json:"allow_insecure_http,omitempty"`
}

// Tokens is the cached OAuth2 session, persisted in the keyring as JSON.
type Tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func configDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "vws")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// LoadConfig reads the config file; returns a zero config if absent.
func LoadConfig() (*Config, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return &Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse config.json: %w", err)
	}
	return &c, nil
}

func writeFileAtomic(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, "."+name+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() { _ = os.Remove(tmp) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	dst := filepath.Join(dir, name)
	var renameErr error
	for attempt := 0; attempt < 8; attempt++ {
		if renameErr = os.Rename(tmp, dst); renameErr == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	cleanup()
	return renameErr
}

// SaveConfig writes the config file atomically with owner-only permissions.
func SaveConfig(c *Config) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, "config.json", data)
}

func keyringGet(user string) (string, error) {
	v, err := keyring.Get(keyringService, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	return v, err
}

func keyringSet(user, value string) error {
	if value == "" {
		return keyringDelete(user)
	}
	return keyring.Set(keyringService, user, value)
}

func keyringDelete(user string) error {
	err := keyring.Delete(keyringService, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// SaveClientSecret / ClientSecret manage the OAuth2 client secret.
func SaveClientSecret(s string) error { return keyringSet(entryClientSecret, s) }
func ClientSecret() (string, error)   { return keyringGet(entryClientSecret) }

// SaveTokens / LoadTokens manage the cached OAuth2 tokens.
func SaveTokens(t *api.TokenResponse) error {
	if t == nil {
		return keyringDelete(entryTokens)
	}
	b, err := json.Marshal(&Tokens{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken})
	if err != nil {
		return err
	}
	return keyringSet(entryTokens, string(b))
}

func LoadTokens() (*Tokens, error) {
	v, err := keyringGet(entryTokens)
	if err != nil || v == "" {
		return nil, err
	}
	var t Tokens
	if err := json.Unmarshal([]byte(v), &t); err != nil {
		return nil, fmt.Errorf("parse cached tokens: %w", err)
	}
	return &t, nil
}

// SaveUserKey / LoadUserKey / DeleteUserKey manage the decrypted 64-byte
// user symmetric key (base64 in the keyring, protected by the OS).
func SaveUserKey(raw []byte) error {
	return keyringSet(entryUserKey, base64.StdEncoding.EncodeToString(raw))
}

func LoadUserKey() (*bwcrypto.SymmetricKey, error) {
	v, err := keyringGet(entryUserKey)
	if err != nil || v == "" {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return nil, fmt.Errorf("stored user key is corrupt: %w", err)
	}
	return bwcrypto.NewSymmetricKey(raw)
}

func DeleteUserKey() error { return keyringDelete(entryUserKey) }

// SaveSyncCache / LoadSyncCache persist the (still-encrypted) vault snapshot.
func SaveSyncCache(sr *api.SyncResponse) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	data, err := json.Marshal(sr)
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, "sync.json", data)
}

func LoadSyncCache() (*api.SyncResponse, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "sync.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no synced vault; run 'vws sync' first")
	}
	if err != nil {
		return nil, err
	}
	var sr api.SyncResponse
	if err := json.Unmarshal(data, &sr); err != nil {
		return nil, fmt.Errorf("parse sync cache: %w", err)
	}
	return &sr, nil
}

// DeleteSyncCache removes the cached vault snapshot if present.
func DeleteSyncCache() error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, "sync.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// DeleteConfig removes config.json if present.
func DeleteConfig() error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Wipe removes every stored secret and config (logout).
// Attempts every deletion even if an earlier one fails.
func Wipe() error {
	var errs []error
	for _, e := range []string{entryClientSecret, entryTokens, entryUserKey} {
		if err := keyringDelete(e); err != nil {
			errs = append(errs, fmt.Errorf("keyring %s: %w", e, err))
		}
	}
	if err := DeleteSyncCache(); err != nil {
		errs = append(errs, fmt.Errorf("sync cache: %w", err))
	}
	if err := DeleteConfig(); err != nil {
		errs = append(errs, fmt.Errorf("config: %w", err))
	}
	return errors.Join(errs...)
}
