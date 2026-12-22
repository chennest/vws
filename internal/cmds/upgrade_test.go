package cmds

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type releaseTransport struct {
	responses map[string]string
	requests  []string
}

func (rt *releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	prefix := "https://api.github.com/repos/" + githubRepo + "/releases/"
	path := strings.TrimPrefix(req.URL.String(), prefix)
	rt.requests = append(rt.requests, path)
	body, ok := rt.responses[path]
	if !ok {
		return nil, fmt.Errorf("unexpected request: %s", path)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func mockRelease(t *testing.T, responses map[string]string) *releaseTransport {
	t.Helper()
	rt := &releaseTransport{responses: responses}
	original := http.DefaultTransport
	http.DefaultTransport = rt
	t.Cleanup(func() { http.DefaultTransport = original })
	return rt
}

func TestUpgradeVersions(t *testing.T) {
	t.Setenv("VWS_GITHUB_TOKEN", "test")
	current := strings.TrimPrefix(Version, "vws ")
	tag := "v" + current
	for _, tc := range []struct {
		name string
		args []string
		path string
		tag  string
		skip bool
	}{
		{"latest matches", nil, "latest", tag, true},
		{"explicit tag matches", []string{"--version", tag}, "", tag, true},
		{"bare version matches", []string{"--version=" + current}, "", tag, true},
		{"force latest", []string{"--force"}, "latest", tag, false},
		{"force pinned", []string{"--version", current, "--force"}, "tags/" + tag, tag, false},
		{"new release", nil, "latest", "v99.0.0", false},
		{"explicit downgrade", []string{"--version", "v0.2.0"}, "tags/v0.2.0", "v0.2.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Omit assets so a requested install stops before touching the executable.
			rt := mockRelease(t, map[string]string{tc.path: fmt.Sprintf(`{"tag_name":%q}`, tc.tag)})
			err := Upgrade(tc.args)
			if tc.skip && err != nil {
				t.Fatal(err)
			}
			if !tc.skip && (err == nil || !strings.Contains(err.Error(), "没有")) {
				t.Fatalf("expected asset lookup, got %v", err)
			}
			var want []string
			if tc.path != "" {
				want = []string{tc.path}
			}
			if !slices.Equal(rt.requests, want) {
				t.Fatalf("requests = %v, want %v", rt.requests, want)
			}
		})
	}
}

func TestUpgradeRequiresChecksum(t *testing.T) {
	archive := "vws-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	if runtime.GOOS == "windows" {
		archive = "vws-windows-" + runtime.GOARCH + ".zip"
	}
	line := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte("expected")), archive)
	for _, tc := range []struct {
		name     string
		manifest string
		wantErr  string
		calls    int
	}{
		{"missing asset", "", "缺少 checksums.txt", 0},
		{"failed download", "", "下载 checksums.txt", 1},
		{"missing entry", strings.ReplaceAll(line, archive, "other.zip"), "缺少 " + archive, 1},
		{"invalid digest", "bad  " + archive, "格式无效", 1},
		{"duplicate entry", line + line, "重复", 1},
		{"mismatch", line, "sha256 校验失败", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rel := ghRelease{Assets: []ghAsset{{ID: 1, Name: archive}}}
			if tc.calls > 0 {
				rel.Assets = append(rel.Assets, ghAsset{ID: 2, Name: "checksums.txt"})
			}
			rt := mockRelease(t, map[string]string{"assets/1": "unexpected contents"})
			if tc.manifest != "" {
				rt.responses["assets/2"] = tc.manifest
			}
			_, err := downloadUpgrade(rel, "test")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected %q, got %v", tc.wantErr, err)
			}
			want := []string{"assets/2", "assets/1"}[:tc.calls]
			if !slices.Equal(rt.requests, want) {
				t.Fatalf("requests = %v, want %v", rt.requests, want)
			}
		})
	}
}
