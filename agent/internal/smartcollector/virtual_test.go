package smartcollector

import (
	"encoding/binary"
	"testing"
)

func TestVirtualWindowsDisk(t *testing.T) {
	desc := make([]byte, 80)
	for _, bus := range []uint32{14, 15} {
		binary.LittleEndian.PutUint32(desc[28:], bus)
		if !virtualWindowsDisk(desc) {
			t.Errorf("missed virtual bus %d", bus)
		}
	}
	binary.LittleEndian.PutUint32(desc[28:], 11) // SATA
	binary.LittleEndian.PutUint32(desc[12:], 40)
	binary.LittleEndian.PutUint32(desc[16:], 50)
	copy(desc[40:], "VMware  \x00")
	copy(desc[50:], "Virtual disk\x00")
	if !virtualWindowsDisk(desc) {
		t.Fatal("missed VMware disk")
	}
	for n := 0; n <= 62; n++ {
		if virtualWindowsDisk(desc[:n]) {
			t.Fatalf("matched incomplete descriptor at length %d", n)
		}
	}
	binary.LittleEndian.PutUint32(desc[12:], 0xffffffff)
	if virtualWindowsDisk(desc) {
		t.Fatal("accepted out-of-range vendor offset")
	}
	copy(desc[50:], "WDC PC SN730\x00")
	if virtualWindowsDisk(desc) {
		t.Fatal("filtered physical disk with unknown vendor")
	}
}

// The Windows viostor driver reports BusTypeScsi for VirtIO block devices.
func TestWindowsVirtIODescriptor(t *testing.T) {
	desc := make([]byte, 64)
	binary.LittleEndian.PutUint32(desc[28:], 1) // SCSI
	binary.LittleEndian.PutUint32(desc[12:], 40)
	binary.LittleEndian.PutUint32(desc[16:], 49)
	copy(desc[40:], "Red Hat \x00VirtIO\x00")
	if !virtualWindowsDisk(desc) {
		t.Fatal("missed Red Hat VirtIO disk")
	}
	copy(desc[49:], "Other disk\x00")
	if virtualWindowsDisk(desc) {
		t.Fatal("vendor alone classified a SCSI disk as virtual")
	}
	copy(desc[40:], "Other   \x00VirtIO\x00")
	if virtualWindowsDisk(desc) {
		t.Fatal("product alone classified a SCSI disk as virtual")
	}
}
