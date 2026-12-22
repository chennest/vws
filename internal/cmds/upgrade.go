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
	"net/url"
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
	Size int    `json:"size"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

// resolveGithubToken optionally finds a GitHub token in
// VWS_GITHUB_TOKEN / GITHUB_TOKEN or `gh auth token`. For public repos a
// token is optional (supplying one avoids GitHub's anonymous rate limit).
func resolveGithubToken() string {
	for _, k := range []string{"VWS_GITHUB_TOKEN", "GITHUB_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	out, err := exec.Command("gh", "auth", "token").Output()
	if err == nil {
		if t := strings.TrimSpace(string(out)); t != "" {
			return t
		}
	}
	return ""
}

func ghAPI(url, token string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "vws-upgrade")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// ghDownloadAsset streams a release asset (binary content).
func ghDownloadAsset(a ghAsset, token string) ([]byte, error) {
	assetURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/assets/%d", githubRepo, a.ID)
	req, err := http.NewRequest(http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", "vws-upgrade")
	resp, err := (&http.Client{Timeout: 300 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", a.Name, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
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

// The release workflow writes one sha256sum entry per archive.
func archiveChecksum(manifest []byte, name string) ([]byte, error) {
	var checksum []byte
	for _, line := range strings.Split(string(manifest), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != name {
			continue
		}
		if checksum != nil {
			return nil, fmt.Errorf("checksums.txt 中 %s 的校验值重复", name)
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != sha256.Size {
			return nil, fmt.Errorf("checksums.txt 中 %s 的 SHA256 格式无效", name)
		}
		checksum = sum
	}
	if checksum == nil {
		return nil, fmt.Errorf("checksums.txt 中缺少 %s 的 SHA256 校验值", name)
	}
	return checksum, nil
}

// Upgrade implements `vws upgrade`: download the latest (or --version)
// release from GitHub and replace the running executable in place.
func Upgrade(args []string) error {
	if err := rejectInlineSecret(args, "token"); err != nil {
		return err
	}
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	version := fs.String("version", "", "target version tag (default: latest release)")
	force := fs.Bool("force", false, "reinstall even if the target version is already installed")
	tokenStdin := fs.Bool("token-stdin", false, "read a GitHub token from stdin")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"version": true})); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: vws upgrade [--version vX.Y.Z] [--force] [--token-stdin]")
	}

	current := strings.TrimPrefix(Version, "vws ")
	releasePath := "latest"
	if *version != "" {
		target := strings.TrimPrefix(*version, "v")
		if !*force && target == current {
			fmt.Printf("已是指定版本 v%s，无需升级。\n", current)
			return nil
		}
		releasePath = "tags/" + url.PathEscape("v"+target)
	}

	var token string
	if *tokenStdin {
		var err error
		token, err = readHiddenInput("GitHub token: ")
		if err != nil {
			return fmt.Errorf("read GitHub token: %w", err)
		}
		if token == "" {
			return fmt.Errorf("empty GitHub token")
		}
	} else {
		token = resolveGithubToken()
	}
	var rel ghRelease
	releaseURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/%s", githubRepo, releasePath)
	if err := ghAPI(releaseURL, token, &rel); err != nil {
		return fmt.Errorf("查询 release %s: %w", releasePath, err)
	}
	if !*force && strings.TrimPrefix(rel.TagName, "v") == current {
		fmt.Printf("已是最新版本 v%s，无需升级。\n", current)
		return nil
	}
	fmt.Printf("目标版本: %s（当前 %s）\n", rel.TagName, Version)

	newBin, err := downloadUpgrade(rel, token)
	if err != nil {
		return err
	}
	return installUpgrade(newBin, rel.TagName)
}

func downloadUpgrade(rel ghRelease, token string) ([]byte, error) {
	// Pick the asset for this platform.
	wantExt := ".tar.gz"
	if runtime.GOOS == "windows" {
		wantExt = ".zip"
	}
	archiveName := "vws-" + runtime.GOOS + "-" + runtime.GOARCH + wantExt
	var archiveAsset, checksumAsset *ghAsset
	for i := range rel.Assets {
		a := &rel.Assets[i]
		switch a.Name {
		case "checksums.txt":
			checksumAsset = a
		case archiveName:
			archiveAsset = a
		}
	}
	if archiveAsset == nil {
		return nil, fmt.Errorf("release %s 没有 %s/%s 的产物", rel.TagName, runtime.GOOS, runtime.GOARCH)
	}
	if checksumAsset == nil {
		return nil, fmt.Errorf("release %s 缺少 checksums.txt，已停止升级", rel.TagName)
	}
	manifest, err := ghDownloadAsset(*checksumAsset, token)
	if err != nil {
		return nil, fmt.Errorf("下载 checksums.txt: %w", err)
	}
	want, err := archiveChecksum(manifest, archiveAsset.Name)
	if err != nil {
		return nil, err
	}

	fmt.Printf("下载 %s (%.1f MiB)...\n", archiveAsset.Name, float64(archiveAsset.Size)/(1<<20))
	archiveBytes, err := ghDownloadAsset(*archiveAsset, token)
	if err != nil {
		return nil, err
	}

	got := sha256.Sum256(archiveBytes)
	if !bytes.Equal(got[:], want) {
		return nil, fmt.Errorf("sha256 校验失败：want %x got %x", want, got)
	}
	fmt.Println("sha256 校验通过")

	return extractBinaryFromArchive(archiveBytes, archiveAsset.Name)
}

func installUpgrade(newBin []byte, tag string) error {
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
	fmt.Printf("已升级到 %s：%s\n", tag, exe)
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
