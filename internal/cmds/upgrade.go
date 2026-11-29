package cmds

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// githubRepo is the release source for self-upgrade.
const githubRepo = "chennest/vws"

type ghAsset struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int    `json:"size"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

// resolveGithubToken finds a GitHub token: --token flag > GITHUB_TOKEN /
// VWS_GITHUB_TOKEN env > `gh auth token`. The repo is private, so a token is
// mandatory.
func resolveGithubToken(flagToken string) (string, error) {
	if flagToken != "" {
		return flagToken, nil
	}
	for _, k := range []string{"VWS_GITHUB_TOKEN", "GITHUB_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			return v, nil
		}
	}
	out, err := exec.Command("gh", "auth", "token").Output()
	if err == nil {
		if t := strings.TrimSpace(string(out)); t != "" {
			return t, nil
		}
	}
	return "", fmt.Errorf("GitHub token 未找到：私有仓库需要认证。请安装并登录 gh CLI，或设置 GITHUB_TOKEN 环境变量")
}

func ghAPI(url, token string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "vws-upgrade")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub API %s: %s", resp.Status, snippet(body))
	}
	return json.Unmarshal(body, out)
}

// ghDownloadAsset streams a release asset (binary content).
func ghDownloadAsset(a ghAsset, token string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "vws-upgrade")
	resp, err := (&http.Client{Timeout: 300 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("download %s: %s %s", a.Name, resp.Status, snippet(body))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

func snippet(b []byte) string {
	if len(b) > 512 {
		b = b[:512]
	}
	return strings.TrimSpace(string(b))
}

// extractBinaryFromArchive pulls the vws executable out of the release
// archive (zip on windows, tar.gz elsewhere).
func extractBinaryFromArchive(archive []byte, name string) ([]byte, error) {
	if strings.HasSuffix(name, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "vws-") && (strings.HasSuffix(f.Name, ".exe") || strings.HasSuffix(f.Name, "/vws")) {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(rc)
			}
		}
		return nil, fmt.Errorf("no vws binary in %s", name)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("no vws binary in %s", name)
		}
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(hdr.Name, "vws-") && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
}

// Upgrade implements `vws upgrade`: download the latest (or --version)
// release from GitHub and replace the running executable in place.
func Upgrade(args []string) error {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	version := fs.String("version", "", "target version tag (default: latest release)")
	tokenFlag := fs.String("token", "", "GitHub token (default: GITHUB_TOKEN env or gh auth token)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"version": true, "token": true})); err != nil {
		return err
	}

	token, err := resolveGithubToken(*tokenFlag)
	if err != nil {
		return err
	}

	// Locate the release.
	var rel ghRelease
	if *version != "" {
		v := strings.TrimPrefix(*version, "v")
		url := fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/v%s", githubRepo, v)
		if err := ghAPI(url, token, &rel); err != nil {
			return fmt.Errorf("查询 release v%s: %w", v, err)
		}
	} else {
		url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", githubRepo)
		if err := ghAPI(url, token, &rel); err != nil {
			return fmt.Errorf("查询最新 release: %w", err)
		}
	}
	fmt.Printf("目标版本: %s（当前 %s）\n", rel.TagName, Version)

	// Pick the asset for this platform.
	wantExt := ".tar.gz"
	if runtime.GOOS == "windows" {
		wantExt = ".zip"
	}
	var archiveAsset, checksumAsset *ghAsset
	for i := range rel.Assets {
		a := rel.Assets[i]
		if a.Name == "checksums.txt" {
			checksumAsset = &rel.Assets[i]
		}
		if strings.HasSuffix(a.Name, wantExt) && strings.Contains(a.Name, runtime.GOOS+"-"+runtime.GOARCH) {
			archiveAsset = &rel.Assets[i]
		}
	}
	if archiveAsset == nil {
		return fmt.Errorf("release %s 没有 %s/%s 的产物", rel.TagName, runtime.GOOS, runtime.GOARCH)
	}

	fmt.Printf("下载 %s (%.1f MiB)...\n", archiveAsset.Name, float64(archiveAsset.Size)/(1<<20))
	archiveBytes, err := ghDownloadAsset(*archiveAsset, token)
	if err != nil {
		return err
	}

	// Verify checksum when checksums.txt is published.
	if checksumAsset != nil {
		sumBytes, err := ghDownloadAsset(*checksumAsset, token)
		if err == nil {
			want := ""
			for _, line := range strings.Split(string(sumBytes), "\n") {
				fields := strings.Fields(line)
				if len(fields) == 2 && fields[1] == archiveAsset.Name {
					want = fields[0]
				}
			}
			if want != "" {
				sum := sha256.Sum256(archiveBytes)
				got := hex.EncodeToString(sum[:])
				if got != want {
					return fmt.Errorf("sha256 校验失败：want %s got %s", want, got)
				}
				fmt.Println("sha256 校验通过")
			}
		}
	}

	newBin, err := extractBinaryFromArchive(archiveBytes, archiveAsset.Name)
	if err != nil {
		return err
	}

	// Replace the running executable: rename self to .old, write the new
	// binary at the original path. On Windows a running exe cannot be
	// deleted, so the stale .old is cleaned up on the next upgrade.
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, _ = resolveSymlink(exe)
	old := exe + ".old"
	_ = os.Remove(old) // clean any stale leftover first
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("重命名当前二进制: %w", err)
	}
	if err := os.WriteFile(exe, newBin, 0o755); err != nil {
		// Try to roll back.
		_ = os.Rename(old, exe)
		return fmt.Errorf("写入新二进制: %w", err)
	}
	if err := os.Remove(old); err != nil {
		fmt.Printf("（旧版本 %s 将在下次升级时清理）\n", old)
	}
	fmt.Printf("已升级到 %s：%s\n", rel.TagName, exe)
	if !samePath(exe, installedPath()) {
		syncInstalledCopy(newBin)
	}
	return nil
}

// samePath compares two paths for equality (case-insensitive on Windows).
func samePath(a, b string) bool {
	absA, err := filepath.Abs(a)
	if err != nil {
		absA = a
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		absB = b
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(absA), filepath.Clean(absB))
	}
	return filepath.Clean(absA) == filepath.Clean(absB)
}

func resolveSymlink(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return path, nil
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	return os.Readlink(path)
}
