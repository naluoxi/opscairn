package main

import (
	"context"
	"os"
	"regexp"
	"runtime"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/shirou/gopsutil/v4/disk"
)

var dsmContainerShare = regexp.MustCompile(`^/volume[1-9][0-9]*/@appdata/ContainerManager/all_shares(/|$)`)

func isDSMHost(synologyConfig string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	info, err := os.Stat(synologyConfig)
	return err == nil && info.Mode().IsRegular()
}

// DSM's service filesystem and Container Manager's internal share targets do
// not represent data volumes. The match is on the mount target, independent
// of source-device naming, capacity, or whether a target is a bind/subvolume.
func isDSMInternalMount(target string) bool {
	return target == "/tmp/SynologyAuthService" || dsmContainerShare.MatchString(target)
}

func (c *metricsCollector) collectDisks(ctx context.Context, details *agentv1.HostDetails, usageAt func(context.Context, string) (*disk.UsageStat, error)) (float64, error) {
	root := "/"
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	rootUsage, err := usageAt(ctx, root)
	if err != nil {
		return 0, err
	}
	details.Disks = append(details.Disks, &agentv1.DiskStats{
		Mountpoint: root, Filesystem: rootUsage.Fstype,
		Total: rootUsage.Total, Used: rootUsage.Used, UsedPercent: rootUsage.UsedPercent,
	})
	partitions, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		details.Unavailable = append(details.Unavailable, "disk_partitions")
		return rootUsage.UsedPercent, nil
	}
	seen := map[string]bool{diskMountKey(root): true}
	for _, partition := range partitions {
		if len(details.Disks) >= 64 {
			break
		}
		target := partition.Mountpoint
		key := diskMountKey(target)
		if seen[key] || (c.dsm && isDSMInternalMount(target)) {
			continue
		}
		if c.ignorePartition != nil && c.ignorePartition(target, partition.Device) {
			continue
		}
		seen[key] = true
		usage, err := usageAt(ctx, target)
		if err != nil {
			details.Unavailable = append(details.Unavailable, "disk:"+target)
			continue
		}
		details.Disks = append(details.Disks, &agentv1.DiskStats{
			Mountpoint: target, Filesystem: partition.Fstype,
			Total: usage.Total, Used: usage.Used, UsedPercent: usage.UsedPercent,
		})
	}
	return rootUsage.UsedPercent, nil
}
