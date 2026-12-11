//go:build !unix

package store

import "math"

// freeBytes cannot measure free space on this platform, so it reports an
// unlimited amount and the low-disk guard never triggers.
func freeBytes(string) (uint64, error) {
	return math.MaxUint64, nil
}
