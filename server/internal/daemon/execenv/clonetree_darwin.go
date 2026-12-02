//go:build darwin

package execenv

import "golang.org/x/sys/unix"

const cloneTreeSupported = true

// cloneTree clones a directory tree with clonefile(2). On APFS the clone
// shares data blocks with src until either side writes; other volumes fail
// with ENOTSUP and dst is not created.
func cloneTreeNative(src, dst string) error {
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}
