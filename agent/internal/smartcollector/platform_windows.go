package smartcollector

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/naluoxi/opscairn/proto/diskhealth"
	"golang.org/x/sys/windows"
)

const (
	storageQueryProperty = 0x002d1400
	storageDevice        = 0
	storageSeekPenalty   = 7
	busATA               = 3
	busSATA              = 11
	busNVMe              = 17
)

var (
	physicalDiskName    = regexp.MustCompile(`(?i)^PhysicalDrive([0-9]{1,4})$`)
	smartctlDiskName    = regexp.MustCompile(`^/dev/pd[0-9]{1,4}$`)
	getDevicePowerState = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetDevicePowerState")
)

func validWindowsDisk(name string) bool { return smartctlDiskName.MatchString(name) }

func findSmartctl() (string, error) {
	// Search trusted installation locations rather than the service's PATH
	// or current directory.
	if executable, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(executable), "smartctl.exe")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	for _, env := range []string{"ProgramW6432", "ProgramFiles", "ProgramFiles(x86)"} {
		dir := os.Getenv(env)
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, "smartmontools", "bin", "smartctl.exe")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", os.ErrNotExist
}

func openDiskQuery(number string) (windows.Handle, error) {
	path, _ := windows.UTF16PtrFromString(`\\.\PhysicalDrive` + number)
	return windows.CreateFile(path, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

func diskProperty(handle windows.Handle, id uint32, data []byte) uint32 {
	// STORAGE_PROPERTY_QUERY with PropertyStandardQuery and an empty
	// AdditionalParameters field.
	var query [12]byte
	binary.LittleEndian.PutUint32(query[:], id)
	var received uint32
	if err := windows.DeviceIoControl(handle, storageQueryProperty, &query[0], uint32(len(query)), &data[0], uint32(len(data)), &received, nil); err != nil {
		return 0
	}
	return received
}

func diskPower(handle windows.Handle) string {
	var active uint32
	ok, _, _ := getDevicePowerState.Call(uintptr(handle), uintptr(unsafe.Pointer(&active)))
	switch {
	case ok == 0:
		return "unknown"
	case active == 0:
		return "suspended"
	default:
		return "active"
	}
}

func windowsDiskPower(name string) string {
	if !validWindowsDisk(name) {
		return "unknown"
	}
	h, err := openDiskQuery(strings.TrimPrefix(name, "/dev/pd"))
	if err != nil {
		return "unknown"
	}
	defer windows.CloseHandle(h)
	// PhysicalDrive numbers can be reused while discovery is cached.
	var desc [1024]byte
	n := diskProperty(h, storageDevice, desc[:])
	if virtualWindowsDisk(desc[:n]) {
		return "virtual"
	}
	return diskPower(h)
}

func windowsDisks(ctx context.Context) ([]device, error) {
	// A multi-string of DOS device aliases. No disk opens are needed to
	// enumerate these names.
	names := make([]uint16, 64*1024)
	n, err := windows.QueryDosDevice(nil, &names[0], uint32(len(names)))
	if err != nil {
		return nil, err
	}
	var numbers []int
	for _, name := range strings.Split(string(utf16.Decode(names[:n])), "\x00") {
		if match := physicalDiskName.FindStringSubmatch(name); match != nil {
			id, _ := strconv.Atoi(match[1])
			numbers = append(numbers, id)
		}
	}
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	out := make([]device, 0, min(len(numbers), diskhealth.MaxDevices+1))
	for _, number := range numbers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		text := strconv.Itoa(number)
		d := device{Name: "/dev/pd" + text, Type: "unknown", media: "unknown"}
		full := len(out) == diskhealth.MaxDevices
		described, virtual := describeWindowsDisk(d, text, full)
		if virtual {
			continue
		}
		out = append(out, described)
		if full {
			break // Return a sentinel for truncation without querying power.
		}
	}
	return out, nil
}

func describeWindowsDisk(d device, number string, full bool) (device, bool) {
	h, err := openDiskQuery(number)
	if err != nil {
		return d, false
	}
	defer windows.CloseHandle(h)
	var desc [1024]byte
	// BusType in STORAGE_DEVICE_DESCRIPTOR follows the four string offsets.
	n := diskProperty(h, storageDevice, desc[:])
	if virtualWindowsDisk(desc[:n]) {
		return d, true
	}
	if full || n < 32 {
		return d, false
	}
	switch binary.LittleEndian.Uint32(desc[28:32]) {
	case busNVMe:
		d.Type, d.Protocol, d.media = "nvme", "NVMe", "nvme"
	case busATA, busSATA:
		d.Type, d.Protocol = "ata", "ATA"
		if diskPower(h) == "active" && diskProperty(h, storageSeekPenalty, desc[:]) >= 9 {
			d.media = "ssd"
			if desc[8] != 0 {
				d.media = "hdd"
			}
		}
	}
	return d, false
}
