package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"vws/internal/api"
)

func isolatedLogin(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AppData", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	if runtime.GOOS == "darwin" {
		t.Setenv("HOME", dir)
	}
	base, err := os.UserConfigDir()
	if err != nil || (base != dir && base != filepath.Join(dir, "Library", "Application Support")) {
		t.Fatal("expected an isolated config directory")
	}
	keyring.MockInit()
	cfg := Config{Server: "https://vault.example.com", ClientID: "user.1"}
	if err := CommitLogin(Config{}, cfg, "secret1", &api.TokenResponse{AccessToken: "access1"}); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return *saved
}

func TestLoginSwitch(t *testing.T) {
	old := isolatedLogin(t)
	if err := SaveSync(&old, &api.SyncResponse{}); err != nil {
		t.Fatal(err)
	}
	if err := keyringSet(entryUserKey, "legacy"); err != nil {
		t.Fatal(err)
	}
	next := Config{Server: "https://second.example.com", ClientID: "user.2"}
	if err := CommitLogin(old, next, "secret2", &api.TokenResponse{AccessToken: "access2"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveTokens(&old, &api.TokenResponse{AccessToken: "stale"}); err == nil {
		t.Fatal("old token refresh accepted")
	}
	if err := SaveSync(&old, &api.SyncResponse{}); err == nil {
		t.Fatal("old sync accepted")
	}
	if _, err := LoadSyncCache(); err == nil {
		t.Fatal("previous sync cache survived")
	}
	if key, err := keyringGet(entryUserKey); err != nil || key != "" {
		t.Fatal("previous user key survived")
	}
	saved, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	secret, tokens, err := Credentials(saved)
	if err != nil || secret != "secret2" || tokens == nil || tokens.AccessToken != "access2" {
		t.Fatalf("incorrect credentials after switch: %v", err)
	}
	saved.Server = old.Server
	if err := SaveConfig(saved); err != nil {
		t.Fatal(err)
	}
	if secret, tokens, err := Credentials(saved); err == nil || secret != "" || tokens != nil {
		t.Fatal("mismatched server accepted")
	}
}

func TestConcurrentLogin(t *testing.T) {
	old := isolatedLogin(t)
	errs := make(chan error, 2)
	for _, id := range []string{"second", "third"} {
		go func() {
			next := Config{Server: old.Server, ClientID: id}
			errs <- CommitLogin(old, next, "secret-"+id, &api.TokenResponse{AccessToken: "access-" + id})
		}()
	}
	first, second := <-errs, <-errs
	if (first == nil) == (second == nil) {
		t.Fatalf("expected exactly one login to succeed: %v, %v", first, second)
	}
	saved, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	secret, tokens, err := Credentials(saved)
	if err != nil || secret != "secret-"+saved.ClientID || tokens == nil || tokens.AccessToken != "access-"+saved.ClientID {
		t.Fatalf("mismatched credentials after concurrent login: %v", err)
	}
}

func TestLoginConfigWriteFailure(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("this test relies on Windows rejecting replacement of a file open without delete sharing")
	}
	old := isolatedLogin(t)
	dir, err := configDir()
	if err != nil {
		t.Fatal(err)
	}
	openConfig, err := os.Open(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer openConfig.Close()
	next := Config{Server: "https://second.example.com", ClientID: "user.2"}
	if err := CommitLogin(old, next, "secret2", &api.TokenResponse{AccessToken: "access2"}); err == nil {
		t.Fatal("expected config publication to fail")
	}
	secret, tokens, err := Credentials(&old)
	if err != nil || secret != "secret1" || tokens == nil || tokens.AccessToken != "access1" {
		t.Fatalf("previous login unavailable: %v", err)
	}
	for _, name := range []string{entryClientSecret, entryTokens} {
		if v, err := keyringGet(entry(name, 2)); err != nil || v != "" {
			t.Fatalf("staged %s was not cleared", name)
		}
	}
}

func TestUnlockExpiry(t *testing.T) {
	cfg := isolatedLogin(t)
	session := unlockSession{cfg.Server, cfg.ClientID, time.Now().Add(time.Minute), make([]byte, 64)}
	save := func() {
		t.Helper()
		data, err := json.Marshal(session)
		if err != nil {
			t.Fatal(err)
		}
		if err := keyringSet(entryUserKey, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	save()
	past := time.Now().Add(-time.Minute)
	if err := Expire(past.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if k, err := LoadUserKey(); err != nil || k == nil {
		t.Fatal("old timer invalidated a newer session")
	}
	session.ExpiresAt = past
	save()
	if k, err := LoadUserKey(); err != nil || k != nil {
		t.Fatal("expired key accepted")
	}
	session.ExpiresAt = time.Now().Add(25 * time.Millisecond)
	save()
	if err := Expire(session.ExpiresAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if v, err := keyringGet(entryUserKey); err != nil || v != "" {
		t.Fatal("timer left expired key in keyring")
	}
	if err := keyringSet(entryUserKey, "legacy-key-without-deadline"); err != nil {
		t.Fatal(err)
	}
	if k, err := LoadUserKey(); err != nil || k != nil {
		t.Fatal("legacy key accepted")
	}
}

func TestLegacyCredentialsNeedFreshLogin(t *testing.T) {
	cfg := isolatedLogin(t)
	if err := Wipe(); err != nil {
		t.Fatal(err)
	}
	cfg.Slot, cfg.LoginID = 0, ""
	if err := SaveConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := keyringSet(entryClientSecret, "legacy"); err != nil {
		t.Fatal(err)
	}
	if secret, tokens, err := Credentials(&cfg); err == nil || secret != "" || tokens != nil {
		t.Fatal("unbound credentials accepted")
	}
	if err := CommitLogin(cfg, cfg, "fresh", &api.TokenResponse{AccessToken: "new"}); err != nil {
		t.Fatal(err)
	}
	if secret, err := keyringGet(entryClientSecret); err != nil || secret != "" {
		t.Fatal("legacy secret survived reauthentication")
	}
}

func TestWriteFileAtomicConcurrent(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := writeFileAtomic(dir, "sync.json", []byte(`{"ok":true}`)); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent writeFileAtomic failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"ok":true}` {
		t.Fatalf("unexpected content: %q", string(got))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sync.json" {
		t.Fatalf("temp files leaked in dir: %v", entries)
	}
}
