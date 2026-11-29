//go:build !windows

package cmds

import "fmt"

// addUserPath is a no-op on POSIX: shells each have their own rc file, so
// Install prints the export line for the user to add instead.
func addUserPath(dir string) error {
	return fmt.Errorf("POSIX 平台请手动配置 shell rc 文件")
}
