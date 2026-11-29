package cmds

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// InstallDir returns the default user-local install directory:
// ~/.local/bin on every platform (XDG convention on Linux/macOS; adopted by
// pipx and other single-binary CLIs on Windows).
func InstallDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, ".local", "bin")
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// installedPath is where `vws install` puts the binary.
func installedPath() string {
	return filepath.Join(InstallDir(), "vws"+exeSuffix())
}

// replaceBinary atomically writes newBin to dst using the .old dance (a
// running Windows exe cannot be deleted, only renamed away).
func replaceBinary(dst string, newBin []byte) error {
	old := dst + ".old"
	_ = os.Remove(old)
	if _, err := os.Lstat(dst); err == nil {
		if err := os.Rename(dst, old); err != nil {
			return fmt.Errorf("重命名旧文件 %s: %w", dst, err)
		}
	}
	if err := os.WriteFile(dst, newBin, 0o755); err != nil {
		return fmt.Errorf("写入 %s: %w", dst, err)
	}
	if err := os.Remove(old); err != nil {
		fmt.Printf("（旧文件 %s 将在下次升级时清理）\n", old)
	}
	return nil
}

// copyFileTo writes src to dst with mode 0755.
func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// pathContains reports whether dir is on PATH (best-effort, case-insensitive
// on Windows).
func pathContains(dir string) bool {
	dir = filepath.Clean(dir)
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(filepath.Clean(p), dir) {
				return true
			}
		} else if filepath.Clean(p) == dir {
			return true
		}
	}
	return false
}

// Install implements `vws install`: copy the running binary to the
// user-local bin directory (~/.local/bin) and make sure it is on PATH.
func Install(args []string) error {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	dir := fs.String("dir", InstallDir(), "安装目录（默认 ~/.local/bin）")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"dir": true})); err != nil {
		return err
	}

	src, err := os.Executable()
	if err != nil {
		return err
	}
	src, _ = resolveSymlink(src)
	dst := filepath.Join(*dir, "vws"+exeSuffix())

	if absSrc, _ := filepath.Abs(src); absSrc == dst {
		return fmt.Errorf("已经在安装位置运行：%s", dst)
	}

	if err := copyFileTo(src, dst); err != nil {
		return fmt.Errorf("安装失败: %w", err)
	}
	fmt.Printf("已安装：%s\n", dst)

	if !pathContains(*dir) {
		if runtime.GOOS == "windows" {
			if err := addUserPath(*dir); err != nil {
				fmt.Printf("自动添加用户 PATH 失败：%v\n请手动执行：\n  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User')+';%s', 'User')\n", err, *dir)
			} else {
				fmt.Printf("已写入用户 PATH（对新终端生效）：%s\n", *dir)
			}
		} else {
			fmt.Printf("⚠ %s 不在 PATH，请把下面这行加进 shell 配置（~/.bashrc / ~/.zshrc）：\n  export PATH=\"%s:$PATH\"\n", *dir, *dir)
		}
	} else {
		fmt.Printf("%s 已在 PATH 中 ✓\n", *dir)
	}
	return nil
}

// syncInstalledCopy refreshes the ~/.local/bin copy after a self-upgrade,
// so `vws upgrade` from a repo checkout also updates the installed binary.
func syncInstalledCopy(newBin []byte) {
	dst := installedPath()
	if _, err := os.Lstat(dst); err != nil {
		return // not installed
	}
	if err := replaceBinary(dst, newBin); err != nil {
		fmt.Fprintf(os.Stderr, "vws: 刷新安装副本 %s 失败：%v\n", dst, err)
		return
	}
	fmt.Printf("已同步更新安装副本：%s\n", dst)
}
