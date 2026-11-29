//go:build windows

package cmds

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// addUserPath appends dir to the per-user PATH environment variable via the
// registry (HKCU\Environment), which is the correct non-truncating way —
// unlike `setx`, this never clips a >1024-char PATH.
func addUserPath(dir string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	cur, _, err := k.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return err
	}
	dir = filepath.Clean(dir)
	for _, p := range filepath.SplitList(cur) {
		if strings.EqualFold(filepath.Clean(p), dir) {
			return nil // already there
		}
	}
	newPath := cur
	if newPath != "" && !strings.HasSuffix(newPath, ";") {
		newPath += ";"
	}
	newPath += dir
	if err := k.SetStringValue("Path", newPath); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "用户 PATH 已更新（已运行中的终端不受影响，新开终端生效）\n")
	return nil
}
