//go:build !unix

package frontendinstall

import "os"

func safeHome(os.FileInfo) bool { return false }
