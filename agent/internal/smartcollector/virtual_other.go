//go:build !linux

package smartcollector

// Windows filters STORAGE_DEVICE_DESCRIPTOR before querying disk power.
// macOS discovery is restricted to native NVMe services.
func (c *Collector) virtualDisk(device) bool { return false }
