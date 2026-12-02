//go:build !darwin

package execenv

import "errors"

const cloneTreeSupported = false

func cloneTreeNative(src, dst string) error {
	return errors.New("execenv: directory clones are not supported on this platform")
}
