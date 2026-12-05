//go:build !(darwin && arm64)

package jetsam

import "errors"

// Raise is a no-op off iOS/darwin; the jetsam limit only exists
// there. Kept so the package still builds (and vets) on the host.
func Raise(mb int) error {
	return errors.New("jetsam limits are only available on darwin/arm64")
}

func Current() (active, inactive int32, err error) {
	return 0, 0, errors.New("jetsam limits are only available on darwin/arm64")
}
