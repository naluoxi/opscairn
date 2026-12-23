package smartcollector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

func TestVirtualDiskIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, vendor, model, driver string
		virtual                     bool
	}{
		{"sata3", " qemu    \n", "HARDDISK  ", "sd", true},
		{"sda", "ATA", "QEMU HARDDISK   \n", "sd", true},
		{"sdb", "VMware ", "Virtual disk", "sd", true},
		{"sdc", "ATA", "VBOX HARDDISK", "", true},
		{"sdd", "Msft", "Virtual Disk", "", true},
		{"sde", "Google", "PersistentDisk", "", true},
		{"vda", "", "", "virtio_blk", true},
		{"xvda", "", "", "xen-blkfront", true},
		{"xvdb", "", "", "vbd\nMODALIAS=xen:vbd", true},
		{"nvme0", "", "Amazon Elastic Block Store", "", true},
		{"nvme0n2", "", "QEMU NVMe Ctrl   ", "", true},
		{"sda", "ATA", "HARDDISK", "sd", false},
		{"sdb", "WDC", "Virtual Disk", "sd", false},
		{"sata4", "", "", "", false},
		{"nvme0n1", "", "WDC PC SN730 SDBPNTY-512G", "", false},
	} {
		c := Collector{ReadFile: func(path string) ([]byte, error) {
			switch path {
			case "/sys/block/" + tc.name + "/device/vendor":
				return []byte(tc.vendor), nil
			case "/sys/block/" + tc.name + "/device/model", "/sys/class/nvme/nvme0/model":
				return []byte(tc.model), nil
			case "/sys/block/" + tc.name + "/device/uevent":
				return []byte("DRIVER=" + tc.driver + "\nMODALIAS=test\n"), nil
			}
			return nil, os.ErrNotExist
		}}
		if got := c.virtualDisk(device{Name: "/dev/" + tc.name}); got != tc.virtual {
			t.Errorf("identity %+v classified virtual=%v", tc, got)
		}
	}
}

func TestDSMVirtualDisksSkippedBeforePower(t *testing.T) {
	c, _, _ := strategyFixture(t, "7.5", "ATA")
	files := map[string]string{
		"/sys/block/sata1/device/vendor": "ATA",
		"/sys/block/sata1/device/model":  "ST4000VM000-2AF166",
		"/sys/block/sata2/device/vendor": "WDC",
		"/sys/block/sata2/device/model":  "WD42EJRX-89BFNY0",
		"/sys/block/sata3/device/vendor": "QEMU    \n",
		"/sys/block/sata3/device/model":  "HARDDISK                \n",
		"/sys/block/sata4/device/vendor": "QEMU    \n",
		"/sys/block/sata4/device/model":  "HARDDISK                \n",
		"/sys/class/nvme/nvme0/model":    "WDC PC SN730 SDBPNTY-512G",
	}
	c.ReadFile = func(path string) ([]byte, error) {
		if value, ok := files[path]; ok {
			return []byte(value), nil
		}
		return nil, os.ErrNotExist
	}
	var power, reads []string
	c.powerState = func(d device) string {
		power = append(power, d.Name)
		return "active"
	}
	run := c.Run
	c.Run = func(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
		if args[0] == "--version" {
			return run(ctx, binary, args...)
		}
		if args[1] == "--scan" {
			return []byte(`{"devices":[
				{"name":"/dev/sata1","type":"sat","protocol":"ATA"},
				{"name":"/dev/sata2","type":"sat","protocol":"ATA"},
				{"name":"/dev/sata3","type":"scsi","protocol":"SCSI"},
				{"name":"/dev/sata3","type":"sat","protocol":"ATA"},
				{"name":"/dev/sata4","type":"sat","protocol":"ATA"},
				{"name":"/dev/nvme0n1","type":"nvme","protocol":"NVMe"}]}`), 0, false
		}
		name := args[len(args)-1]
		reads = append(reads, name)
		return fmt.Appendf(nil, `{"serial_number":%q,"smart_status":{"passed":true}}`, name), 0, false
	}
	s := c.Refresh(t.Context())
	want := []string{"/dev/sata1", "/dev/sata2", "/dev/nvme0"}
	if s.Status != "ok" || s.Truncated || len(s.Disks) != 3 || !slices.Equal(power, want) || !slices.Equal(reads, want) {
		t.Fatalf("status %s, disks %d, power %v, reads %v", s.Status, len(s.Disks), power, reads)
	}
}

func TestVirtualReplacementInvalidatesSamplesAndRaw(t *testing.T) {
	for _, rawFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("rawFirst=%t", rawFirst), func(t *testing.T) {
			testVirtualReplacement(t, rawFirst)
		})
	}
}

func testVirtualReplacement(t *testing.T, rawFirst bool) {
	c, now, calls := strategyFixture(t, "7.5", "NVMe")
	id := c.Poll(t.Context()).Disks[0].ID
	read := c.ReadFile
	c.ReadFile = func(path string) ([]byte, error) {
		if path == "/sys/class/nvme/nvme0/model" {
			return []byte("QEMU NVMe Ctrl"), nil
		}
		return nil, os.ErrNotExist
	}
	power := c.powerState
	c.powerState = func(device) string { t.Fatal("queried virtual device power"); return "" }
	c.Temperature = func(device) (*string, bool) { t.Fatal("read virtual temperature"); return nil, false }
	if rawFirst {
		if r := c.Raw(t.Context(), id); r.Code != "device_unavailable" || r.Text != "" || len(c.devices) != 0 || len(c.entries) != 0 {
			t.Fatal("raw read allowed or cached after replacement", r)
		}
	}
	for _, elapsed := range []time.Duration{time.Second, time.Minute} {
		*now = now.Add(elapsed)
		s := c.Poll(t.Context())
		if s.Status != "ok" || s.Truncated || len(s.Disks)+len(c.devices)+len(c.entries) != 0 || *calls != 1 {
			t.Fatal("virtual replacement retained or sampled", s, *calls)
		}
	}
	c.ReadFile, c.powerState = read, power
	if r := c.Raw(t.Context(), id); r.Code != "device_unavailable" {
		t.Fatal("old raw binding retained")
	}
	if s := c.Poll(t.Context()); *calls != 2 || len(s.Disks) != 1 || s.Disks[0].FullSequence != s.CollectionSequence {
		t.Fatal("replaced disk did not get a fresh sample")
	}
}

func TestVirtualDisksDoNotConsumeLimit(t *testing.T) {
	c, _, calls := strategyFixture(t, "7.5", "ATA")
	var devices []device
	for i := 0; i < diskhealth.MaxDevices; i++ {
		devices = append(devices, device{Name: fmt.Sprintf("/dev/loop%d", i), Type: "sat", Protocol: "ATA"})
	}
	for _, name := range []string{"ram0", "zram0", "md0", "dm-0", "sda"} {
		devices = append(devices, device{Name: "/dev/" + name, Type: "sat", Protocol: "ATA"})
	}
	data, err := json.Marshal(map[string][]device{"devices": devices})
	if err != nil {
		t.Fatal(err)
	}
	run := c.Run
	c.Run = func(ctx context.Context, binary string, args ...string) ([]byte, int, bool) {
		if len(args) > 1 && args[1] == "--scan" {
			return data, 0, false
		}
		return run(ctx, binary, args...)
	}
	s := c.Poll(t.Context())
	if s.Status != "ok" || s.Truncated || len(s.Disks) != 1 || s.Disks[0].Path != "/dev/sda" || *calls != 1 {
		t.Fatal("virtual disks consumed sample slots", s, *calls)
	}
}
