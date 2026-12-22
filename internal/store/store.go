// Package store persists vws state: a plain JSON config for non-secret
// settings, the OS keyring for secrets, and an encrypted-at-rest sync cache.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"

	"vws/internal/api"
	"vws/internal/bwcrypto"
)

const (
	keyringService    = "vws"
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
	LoginID           string             `json:"login_id,omitempty"`
	Slot              int                `json:"credential_slot,omitempty"`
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
	if c.Slot < 0 || c.Slot > 2 || (c.Slot == 0) != (c.LoginID == "") {
		return nil, errors.New("invalid credential slot in config.json")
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

func saveTokens(slot int, t *api.TokenResponse) error {
	name := entry(entryTokens, slot)
	if t == nil {
		return keyringDelete(name)
	}
	b, err := json.Marshal(&Tokens{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken})
	if err != nil {
		return err
	}
	return keyringSet(name, string(b))
}

func loadTokens(slot int) (*Tokens, error) {
	v, err := keyringGet(entry(entryTokens, slot))
	if err != nil || v == "" {
		return nil, err
	}
	var t Tokens
	if err := json.Unmarshal([]byte(v), &t); err != nil {
		return nil, fmt.Errorf("parse cached tokens: %w", err)
	}
	return &t, nil
}

type unlockSession struct {
	Server    string
	ClientID  string
	ExpiresAt time.Time
	UserKey   []byte
}

// Read and expire under the same lock so an old timer cannot clear a newer unlock.
func currentSession() (*unlockSession, error) {
	v, err := keyringGet(entryUserKey)
	if err != nil || v == "" {
		return nil, err
	}
	var session unlockSession
	if json.Unmarshal([]byte(v), &session) != nil || !time.Now().Before(session.ExpiresAt) {
		// Pre-expiry versions stored only a base64 key.
		return nil, keyringDelete(entryUserKey)
	}
	return &session, nil
}

func LoadUserKey() (*bwcrypto.SymmetricKey, error) {
	var key *bwcrypto.SymmetricKey
	err := withState(nil, func() error {
		session, err := currentSession()
		if err != nil || session == nil {
			return err
		}
		cfg, err := LoadConfig()
		if err != nil {
			return err
		}
		if cfg.LoginID == "" || cfg.Server != session.Server || cfg.ClientID != session.ClientID {
			return keyringDelete(entryUserKey)
		}
		key, err = bwcrypto.NewSymmetricKey(session.UserKey)
		return err
	})
	return key, err
}

func DeleteUserKey() error {
	return withState(nil, func() error { return keyringDelete(entryUserKey) })
}

// Publish the key last. A failed timer launch leaves no new session to clean up.
func Unlock(cfg *Config, raw []byte, ttl time.Duration) error {
	return withState(cfg, func() error {
		if ttl <= 0 || cfg.LoginID == "" {
			return errors.New("unlock requires a login and a positive lifetime")
		}
		expires := time.Now().Add(ttl)
		data, err := json.Marshal(unlockSession{cfg.Server, cfg.ClientID, expires, raw})
		if err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		timer := exec.Command(exe, "_expire", expires.Format(time.RFC3339Nano))
		timer.SysProcAttr = timerProcess()
		if err := timer.Start(); err != nil {
			return fmt.Errorf("start auto-lock: %w", err)
		}
		_ = timer.Process.Release()
		return keyringSet(entryUserKey, string(data))
	})
}

// Expire removes the key even when the CLI is idle. LoadUserKey independently
// checks the deadline in case the timer was interrupted by a reboot.
func Expire(deadline string) error {
	expires, err := time.Parse(time.RFC3339Nano, deadline)
	if err != nil {
		return errors.New("invalid auto-lock deadline")
	}
	for time.Now().Before(expires) {
		time.Sleep(time.Until(expires))
	}
	return withState(nil, func() error {
		_, err := currentSession()
		return err
	})
}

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
	return withState(nil, func() error {
		var errs []error
		for slot := 0; slot <= 2; slot++ {
			if err := clearSlot(slot); err != nil {
				errs = append(errs, err)
			}
		}
		if err := keyringDelete(entryUserKey); err != nil {
			errs = append(errs, err)
		}
		if err := DeleteSyncCache(); err != nil {
			errs = append(errs, fmt.Errorf("sync cache: %w", err))
		}
		if err := DeleteConfig(); err != nil {
			errs = append(errs, fmt.Errorf("config: %w", err))
		}
		return errors.Join(errs...)
	})
}
