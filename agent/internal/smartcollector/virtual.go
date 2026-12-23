package smartcollector

import (
	"encoding/binary"
	"strings"
)

// Only match identities that identify the device itself as emulated. A guest
// can also own physical disks through a passed-through controller.
func virtualModel(vendor, model string) bool {
	vendor = strings.ToUpper(strings.TrimSpace(vendor))
	model = strings.ToUpper(strings.TrimSpace(model))
	switch model {
	case "QEMU HARDDISK", "QEMU NVME CTRL", "VBOX HARDDISK", "AMAZON ELASTIC BLOCK STORE":
		return true
	}
	switch vendor {
	case "QEMU":
		return true
	case "RED HAT":
		return model == "VIRTIO"
	case "VMWARE", "MSFT", "MICROSOFT":
		return model == "VIRTUAL DISK"
	case "GOOGLE":
		return model == "PERSISTENTDISK"
	}
	return false
}

// VendorIdOffset and ProductIdOffset point to NUL-terminated strings in
// STORAGE_DEVICE_DESCRIPTOR. Only inspect bytes returned by the driver.
func virtualWindowsDisk(desc []byte) bool {
	if len(desc) < 32 {
		return false
	}
	const (
		busVirtual           = 14
		busFileBackedVirtual = 15
	)
	switch binary.LittleEndian.Uint32(desc[28:32]) {
	case busVirtual, busFileBackedVirtual:
		return true
	}
	field := func(offset int) string {
		start := binary.LittleEndian.Uint32(desc[offset:])
		if start < 36 || start >= uint32(len(desc)) {
			return ""
		}
		value, _, ok := strings.Cut(string(desc[start:]), "\x00")
		if !ok {
			return ""
		}
		return value
	}
	return virtualModel(field(12), field(16))
}
