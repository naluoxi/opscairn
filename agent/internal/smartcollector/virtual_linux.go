package smartcollector

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

var softwareBlock = regexp.MustCompile(`^(?:loop|ram|zram|md|dm-)[0-9]+$`)

// DSM can expose the same block device under multiple /dev names, including
// separate nodes with the same device number. Use the kernel's sysfs name.
func blockName(path string) string {
	var stat unix.Stat_t
	if unix.Stat(path, &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFBLK {
		link := fmt.Sprintf("/sys/dev/block/%d:%d", unix.Major(stat.Rdev), unix.Minor(stat.Rdev))
		if target, err := os.Readlink(link); err == nil {
			return filepath.Base(target)
		}
	}
	return filepath.Base(path)
}

// Use cached kernel attributes only. In particular, even a smartctl power
// check may send a command to the disk. Missing attributes are inconclusive.
func (c *Collector) virtualDisk(d device) bool {
	name := filepath.Base(d.Name)
	if c.Run == nil && c.ReadFile == nil {
		name = blockName(d.Name)
	}
	if softwareBlock.MatchString(name) {
		return true
	}
	if c.Run != nil && c.ReadFile == nil {
		// An injected scan must not classify fixture names using the host's disks.
		return false
	}
	if match := nvmeDevice.FindStringSubmatch(name); match != nil {
		model, _ := c.read("/sys/class/nvme/" + match[1] + "/model")
		return virtualModel("", string(model))
	}
	dir := "/sys/block/" + name + "/device/"
	vendor, _ := c.read(dir + "vendor")
	model, _ := c.read(dir + "model")
	if virtualModel(string(vendor), string(model)) {
		return true
	}
	event, _ := c.read(dir + "uevent")
	for line := range strings.SplitSeq(string(event), "\n") {
		switch line {
		case "DRIVER=virtio_blk", "DRIVER=xen-blkfront", "MODALIAS=xen:vbd":
			return true
		}
	}
	return false
}
