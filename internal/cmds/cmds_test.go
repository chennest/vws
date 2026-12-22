package cmds

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vws/internal/api"
	"vws/internal/bwcrypto"
	"vws/internal/store"
)

func mkItem(name, user string) plainItem {
	return plainItem{Name: name, Username: user, Password: "pw-" + user}
}

func TestSecretArguments(t *testing.T) {
	for _, tc := range []struct {
		run  func([]string) error
		flag string
	}{
		{Login, "--client-secret"},
		{Unlock, "--password"},
		{Upgrade, "--token"},
	} {
		for _, args := range [][]string{{tc.flag, "private"}, {tc.flag + "=private"}, {tc.flag + "-stdin=private"}} {
			err := tc.run(args)
			if err == nil || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), tc.flag+"-stdin") {
				t.Fatalf("expected safe migration advice for %s, got %v", tc.flag, err)
			}
		}
	}
	if err := Unlock([]string{"--ttl", "0"}); err == nil || !strings.Contains(err.Error(), "--ttl") {
		t.Fatal("zero unlock lifetime accepted")
	}
}

func TestSkillBoundaries(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"", ".", "..", "../other", `..\other`, "/absolute", "x:y", "name. "} {
		if err := validateSkillName(name); err == nil {
			t.Fatalf("accepted unsafe name %q", name)
		}
	}
	if err := os.Mkdir("source", 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("source/SKILL.md", "---\nname: example\n---")
	run := func(args ...string) error {
		return Skill(append(args, "--target", "agents", "--scope", "project"))
	}
	if err := run("add", "source/SKILL.md"); err != nil {
		t.Fatal(err)
	}
	write("source/SKILL.md", "updated")
	parent := filepath.Join(".agents", "skills")
	file := filepath.Join(parent, "example", "SKILL.md")
	if err := os.Link(file, "outside.md"); err != nil {
		t.Fatal(err)
	}
	if err := run("update", "--name", "example"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile("outside.md"); err != nil || string(data) != "---\nname: example\n---" {
		t.Fatalf("update modified a linked file outside the skill: %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "updated" {
		t.Fatalf("update failed: %v", err)
	}
	if err := os.Mkdir(filepath.Join(parent, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := run("remove", "other"); err == nil {
		t.Fatal("directory without SKILL.md accepted")
	}
	if err := run("remove", "example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("skill still present: %v", err)
	}
}

// fixture mirrors a typical vault's shape: URL-named items with several
// accounts, plain multi-account names, and unique names.
func fixture() []plainItem {
	return []plainItem{
		mkItem("http://10.0.0.10:5174", "admin"),
		mkItem("http://10.0.0.10:5174", "testuser1"),
		mkItem("http://10.0.0.10:5174", "member3"),
		mkItem("api.example.com", "svcadmin"),
		mkItem("api.example.com", "read_user"),
		mkItem("api.example.com:30002", "svcadmin"),
		mkItem("cloud.example.com", "alice@example.com"),
		mkItem("dup-user.example", "same"),
		mkItem("dup-user.example", "same"),
		mkItem("no-user.example", ""),
	}
}

func TestSelectItem(t *testing.T) {
	items := fixture()
	tests := []struct {
		name     string
		sel      string
		fbUser   string
		wantUser string
		wantErr  string
	}{
		// Literal matches win, colons and all.
		{"unique literal", "cloud.example.com", "", "alice@example.com", ""},
		{"URL literal single account", "api.example.com:30002", "", "svcadmin", ""},
		// URL name, multi account: --username filters.
		{"URL literal + username", "http://10.0.0.10:5174", "admin", "admin", ""},
		{"URL literal + missing user", "http://10.0.0.10:5174", "nosuch", "", `no item "http://10.0.0.10:5174" with username "nosuch"`},
		// Inline selectors.
		{"inline selector", "api.example.com:read_user", "", "read_user", ""},
		{"inline selector URL name", "http://10.0.0.10:5174:admin", "", "admin", ""},
		{"inline selector URL name 2", "http://10.0.0.10:5174:testuser1", "", "testuser1", ""},
		// Ambiguity is an error listing usernames.
		{"ambiguous plain", "api.example.com", "", "", "ambiguous"},
		{"ambiguous URL literal", "http://10.0.0.10:5174", "", "", "ambiguous"},
		{"ambiguity lists usernames", "api.example.com", "", "", "svcadmin, read_user"},
		// Misses.
		{"unknown name", "nope.example", "", "", "no item named"},
		{"unknown inline name", "nope.example:x", "", "", "no item named"},
		{"single item username mismatch", "cloud.example.com", "wrong", "", `no item "cloud.example.com" with username "wrong"`},
		{"inline + fallback both miss", "api.example.com", "nosuch", "", `with username "nosuch"`},
		// Duplicate usernames across items still refuse, without repeating
		// the username in the message.
		{"dup usernames deduped in error", "dup-user.example", "", "", "usernames: same"},
		{"dup usernames + selector still ambiguous", "dup-user.example:same", "", "", "ambiguous"},
		// Empty username item is reachable by literal name.
		{"item without username", "no-user.example", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			it, err := selectItem(items, tt.sel, tt.fbUser)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got item %q", tt.wantErr, it.Name)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if it.Username != tt.wantUser {
				t.Fatalf("username = %q, want %q", it.Username, tt.wantUser)
			}
		})
	}
}

func TestEnvName(t *testing.T) {
	cases := map[[2]string]string{
		{"cloud.example.com", "password"}: "CLOUD_EXAMPLE_COM_PASSWORD",
		{"api.example.com", "uri"}:        "API_EXAMPLE_COM_URI",
		{"site", "username"}:              "SITE_USERNAME",
		{"http://h:1", "password"}:        "HTTP___H_1_PASSWORD",
		{"a b", "c d"}:                    "A_B_C_D",
	}
	for in, want := range cases {
		if got := envName(in[0], in[1]); got != want {
			t.Errorf("envName(%q,%q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestRenewTokenWith(t *testing.T) {
	t.Run("no refresh token falls back to client_credentials", func(t *testing.T) {
		var gotGrant, gotID, gotSecret string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			gotGrant = r.FormValue("grant_type")
			gotID = r.FormValue("client_id")
			gotSecret = r.FormValue("client_secret")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","token_type":"Bearer","expires_in":3600}`))
		}))
		defer srv.Close()

		c, err := api.New(srv.URL, true)
		if err != nil {
			t.Fatal(err)
		}
		tr, err := renewTokenWith(c, "user.123", &store.Tokens{AccessToken: "old"}, "sec-xyz")
		if err != nil {
			t.Fatalf("renewTokenWith failed: %v", err)
		}
		if tr.AccessToken != "fresh-tok" {
			t.Fatalf("access_token = %q, want fresh-tok", tr.AccessToken)
		}
		if gotGrant != "client_credentials" || gotID != "user.123" || gotSecret != "sec-xyz" {
			t.Fatalf("unexpected form: grant=%q id=%q secret=%q", gotGrant, gotID, gotSecret)
		}
	})

	t.Run("failed refresh token falls back to client_credentials", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			_ = r.ParseForm()
			if r.FormValue("grant_type") == "refresh_token" {
				http.Error(w, "invalid_grant", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"relogin-tok"}`))
		}))
		defer srv.Close()

		c, err := api.New(srv.URL, true)
		if err != nil {
			t.Fatal(err)
		}
		tr, err := renewTokenWith(c, "user.123", &store.Tokens{RefreshToken: "stale-rt"}, "sec-xyz")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tr.AccessToken != "relogin-tok" || calls != 2 {
			t.Fatalf("token=%q calls=%d, want relogin-tok and 2 calls", tr.AccessToken, calls)
		}
	})

	t.Run("no saved credentials returns actionable error", func(t *testing.T) {
		c, err := api.New("http://127.0.0.1:1", true)
		if err != nil {
			t.Fatal(err)
		}
		_, err = renewTokenWith(c, "", nil, "")
		if err == nil || !strings.Contains(err.Error(), "vws login") {
			t.Fatalf("expected error mentioning vws login, got %v", err)
		}
	})
}

func TestReorderFlagsStopsAtDoubleDash(t *testing.T) {
	in := []string{"item1", "--username", "alice", "--", "cmd", "--flag", "val"}
	got := reorderFlags(in, map[string]bool{"username": true})
	want := []string{"--username", "alice", "item1", "--", "cmd", "--flag", "val"}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestPreloginKdf(t *testing.T) {
	mem, par := 64, 4
	argon := preloginKdf(&api.PreloginResponse{
		KdfAlias:       1,
		KdfIterations:  0,
		KdfMemory:      &mem,
		KdfParallelism: &par,
	})
	if argon.Type != 1 || argon.Iterations != 3 || argon.MemoryMiB != 64 || argon.Parallelism != 4 {
		t.Fatalf("unexpected argon2id kdf: %+v", argon)
	}

	pbkdf := preloginKdf(&api.PreloginResponse{
		KdfTypeRaw:    0,
		KdfIterations: 600000,
	})
	if pbkdf.Type != 0 || pbkdf.Iterations != 600000 {
		t.Fatalf("unexpected pbkdf2 kdf: %+v", pbkdf)
	}
}

func encryptType2ForTest(t *testing.T, k *bwcrypto.SymmetricKey, pt []byte) string {
	t.Helper()
	iv := []byte("0123456789abcdef")
	block, err := aes.NewCipher(k.EncKey)
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(pt)%aes.BlockSize
	padded := make([]byte, len(pt)+pad)
	copy(padded, pt)
	for i := len(pt); i < len(padded); i++ {
		padded[i] = byte(pad)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	m := hmac.New(sha256.New, k.MacKey)
	m.Write(iv)
	m.Write(ct)
	mac := m.Sum(nil)
	b64 := base64.StdEncoding.EncodeToString
	return "2." + b64(iv) + "|" + b64(ct) + "|" + b64(mac)
}

func TestDecryptCiphersPerCipherKey(t *testing.T) {
	rawUserKey := make([]byte, 64)
	rawItemKey := make([]byte, 64)
	for i := range rawUserKey {
		rawUserKey[i] = byte(i + 1)
		rawItemKey[i] = byte(200 - i)
	}
	userKey, err := bwcrypto.NewSymmetricKey(rawUserKey)
	if err != nil {
		t.Fatal(err)
	}
	itemKey, err := bwcrypto.NewSymmetricKey(rawItemKey)
	if err != nil {
		t.Fatal(err)
	}

	legacy := api.Cipher{
		ID:    "legacy-1",
		Name:  encryptType2ForTest(t, userKey, []byte("legacy.example.com")),
		Notes: encryptType2ForTest(t, userKey, []byte("legacy-note")),
	}
	perCipher := api.Cipher{
		ID:    "modern-1",
		Key:   encryptType2ForTest(t, userKey, rawItemKey),
		Name:  encryptType2ForTest(t, itemKey, []byte("grafana.tai.deeepseek.net")),
		Notes: encryptType2ForTest(t, itemKey, []byte("modern-note")),
		Login: &struct {
			Username string `json:"username"`
			Password string `json:"password"`
			TOTP     string `json:"totp"`
			Uris     []struct {
				Uri string `json:"uri"`
			} `json:"uris"`
		}{
			Username: encryptType2ForTest(t, itemKey, []byte("admin")),
			Password: encryptType2ForTest(t, itemKey, []byte("s3cr3t")),
			Uris: []struct {
				Uri string `json:"uri"`
			}{{Uri: encryptType2ForTest(t, itemKey, []byte("https://grafana.tai.deeepseek.net"))}},
		},
		Fields: []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
			Type  int    `json:"type"`
		}{{
			Name:  encryptType2ForTest(t, itemKey, []byte("token")),
			Value: encryptType2ForTest(t, itemKey, []byte("tok-123")),
		}},
	}
	badKey := api.Cipher{
		ID:   "bad-key-1",
		Key:  encryptType2ForTest(t, itemKey, rawItemKey), // wrong wrapping key
		Name: encryptType2ForTest(t, itemKey, []byte("unreadable")),
	}

	got := decryptCiphers(userKey, []api.Cipher{legacy, perCipher, badKey})
	if len(got) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(got), got)
	}
	if got[0].Name != "legacy.example.com" || got[0].Notes != "legacy-note" {
		t.Fatalf("legacy mismatch: %+v", got[0])
	}
	if got[1].Name != "grafana.tai.deeepseek.net" ||
		got[1].Username != "admin" ||
		got[1].Password != "s3cr3t" ||
		got[1].URI != "https://grafana.tai.deeepseek.net" ||
		got[1].Notes != "modern-note" ||
		len(got[1].Fields) != 1 || got[1].Fields[0].Name != "token" || got[1].Fields[0].Value != "tok-123" {
		t.Fatalf("per-cipher mismatch: %+v", got[1])
	}
}
