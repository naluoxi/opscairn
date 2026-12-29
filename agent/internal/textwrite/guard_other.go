//go:build !linux && !darwin

package textwrite

import "os"

// Windows checks links and attributes while holding an exclusive write handle.
func checkMetadata(*os.File) error { return nil }
