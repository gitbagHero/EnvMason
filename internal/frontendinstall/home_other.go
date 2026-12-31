//go:build !unix

package frontendinstall

import "os"

func safeHome(os.FileInfo) bool { return false }

const readPinFlags = os.O_RDONLY

func safePin(os.FileInfo, BootstrapFile) bool { return false }
