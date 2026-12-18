//go:build !linux

package smartcollector

// Other platforms use the existing platform-specific lookup.
func trustedSmartctl(string) bool { return true }
