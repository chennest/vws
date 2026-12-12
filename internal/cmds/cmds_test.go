package cmds

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vws/internal/api"
	"vws/internal/store"
)

func mkItem(name, user string) plainItem {
	return plainItem{Name: name, Username: user, Password: "pw-" + user}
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
