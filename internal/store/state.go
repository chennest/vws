package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"vws/internal/api"
)

// Hold the process-wide file lock only during local reads and writes. The
// login ID invalidates responses that were in flight during a login/logout.
func withState(expected *Config, fn func() error) error {
	dir, err := configDir()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f); err != nil {
		return fmt.Errorf("lock local state: %w", err)
	}
	if expected != nil {
		current, err := LoadConfig()
		if err != nil {
			return err
		}
		if current.LoginID != expected.LoginID || current.Slot != expected.Slot ||
			current.Server != expected.Server || current.ClientID != expected.ClientID {
			return errors.New("login changed during operation, retry the command")
		}
	}
	return fn()
}

type account struct {
	Server   string
	ClientID string
	LoginID  string
	Secret   string
}

func entry(name string, slot int) string {
	if slot == 0 {
		return name // pre-binding keyring entry
	}
	return fmt.Sprintf("%s.%d", name, slot)
}

func clearSlot(slot int) error {
	return errors.Join(keyringDelete(entry(entryTokens, slot)), keyringDelete(entry(entryClientSecret, slot)))
}

// CommitLogin stages credentials in the inactive slot. Publishing config.json
// is the commit point, so a crash can never pair a new secret with an old host.
func CommitLogin(previous, next Config, secret string, tokens *api.TokenResponse) error {
	return withState(&previous, func() error {
		next.LoginID = rand.Text()
		next.Slot = 1
		if previous.Slot == 1 {
			next.Slot = 2
		}
		record, err := json.Marshal(account{next.Server, next.ClientID, next.LoginID, secret})
		if err != nil {
			return err
		}
		if err := keyringSet(entry(entryClientSecret, next.Slot), string(record)); err != nil {
			return fmt.Errorf("stage client secret: %w", err)
		}
		if err := saveTokens(next.Slot, tokens); err != nil {
			return errors.Join(fmt.Errorf("stage tokens: %w", err), clearSlot(next.Slot))
		}
		if err := SaveConfig(&next); err != nil {
			return errors.Join(fmt.Errorf("save config: %w", err), clearSlot(next.Slot))
		}
		cleanup := clearSlot(previous.Slot)
		if previous.LoginID == "" || previous.Server != next.Server || previous.ClientID != next.ClientID {
			cleanup = errors.Join(cleanup, keyringDelete(entryUserKey), DeleteSyncCache())
		}
		if cleanup != nil {
			return fmt.Errorf("login saved but previous state could not be removed: %w", cleanup)
		}
		return nil
	})
}

func Credentials(cfg *Config) (string, *Tokens, error) {
	var saved account
	var tokens *Tokens
	err := withState(cfg, func() error {
		if cfg.LoginID == "" {
			return errors.New("saved credentials predate account binding, run 'vws login' once")
		}
		v, err := keyringGet(entry(entryClientSecret, cfg.Slot))
		if err != nil {
			return fmt.Errorf("read client secret from keyring: %w", err)
		}
		if json.Unmarshal([]byte(v), &saved) != nil || saved.Secret == "" ||
			saved.LoginID != cfg.LoginID || saved.Server != cfg.Server || saved.ClientID != cfg.ClientID {
			return errors.New("saved credentials do not match the configured account, run 'vws login --client-secret-stdin' to replace them")
		}
		tokens, err = loadTokens(cfg.Slot)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	return saved.Secret, tokens, nil
}

func SaveTokens(cfg *Config, tokens *api.TokenResponse) error {
	return withState(cfg, func() error { return saveTokens(cfg.Slot, tokens) })
}

func SaveSync(cfg *Config, sr *api.SyncResponse) error {
	return withState(cfg, func() error {
		if err := SaveConfig(cfg); err != nil {
			return err
		}
		return SaveSyncCache(sr)
	})
}
