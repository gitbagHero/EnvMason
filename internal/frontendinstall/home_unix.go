//go:build unix

package frontendinstall

import (
	"os"
	"syscall"
)

func safeHome(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && info.Mode().Perm()&0022 == 0 && info.Mode().Perm()&0300 == 0300
}
