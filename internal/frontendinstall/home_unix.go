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

const readPinFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func safePin(info os.FileInfo, pin BootstrapFile) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid() && stat.Nlink == 1 && info.Mode() == bootstrapMode(pin.Name) && info.Size() == int64(pin.Bytes)
}
