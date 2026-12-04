package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/disk"
	"google.golang.org/protobuf/proto"
)

const dsmMountinfoFixture = `25 1 9:0 / / rw - ext4 /dev/md0 rw
30 25 0:30 / /volume1 rw - btrfs /dev/mapper/fixture-one rw,subvol=/
31 25 0:31 / /volume2 rw - btrfs /dev/mapper/fixture-two rw,subvol=/
32 25 7:0 / /tmp/SynologyAuthService rw - ext4 /dev/loop0 rw
33 30 0:30 /@share-alpha /volume1/@appdata/ContainerManager/all_shares/alpha rw - btrfs /dev/mapper/fixture-one rw,subvol=/@share-alpha
34 30 0:31 /@share-beta /volume1/@appdata/ContainerManager/all_shares/beta\040test rw - btrfs /dev/mapper/fixture-two rw,subvol=/@share-beta
35 25 9:5 / /fixture-managed rw - ext4 /dev/md5 rw
`

const linuxMountinfoFixture = `25 1 8:0 / / rw - ext4 /dev/sda rw
30 25 0:30 /@data /data rw - btrfs /dev/sdb rw,subvol=/@data
31 25 0:30 /@backup /mnt/backup rw - btrfs /dev/sdb rw,subvol=/@backup
32 25 8:4 / /mnt/archive rw - ext4 /dev/sdc rw
33 25 7:0 / /tmp/SynologyAuthService rw - ext4 /dev/loop0 rw
34 25 0:30 /@share /volume7/@appdata/ContainerManager/all_shares/fixture rw - btrfs /dev/sdb rw,subvol=/@share
35 25 0:30 /@data/src /ordinary-bind rw - btrfs /dev/sdb rw,subvol=/@data
36 25 8:6 / /fixture-managed rw - ext4 /dev/sdd rw
`

func TestDSMMountMetricsPreserveRealVolumes(t *testing.T) {
	for _, test := range []struct {
		name      string
		mountinfo string
		dsm       bool
		want      []string
	}{
		{"DSM", dsmMountinfoFixture, true, []string{"/", "/volume1", "/volume2"}},
		{"DSM higher volume number", strings.ReplaceAll(dsmMountinfoFixture, "/volume2", "/volume12"), true, []string{"/", "/volume1", "/volume12"}},
		{"plain Linux", linuxMountinfoFixture, false, []string{"/", "/data", "/mnt/backup", "/mnt/archive", "/tmp/SynologyAuthService", "/volume7/@appdata/ContainerManager/all_shares/fixture"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := diskMetricsFixture(t, test.mountinfo, test.dsm)
			wire, err := proto.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var decoded agentv1.HostMetrics
			if err := proto.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, row := range decoded.Details.Disks {
				got = append(got, row.Mountpoint)
			}
			if !slices.Equal(got, test.want) || decoded.DiskUsage != 25 || len(decoded.Details.Unavailable) != 0 {
				t.Fatalf("unexpected disk telemetry: %v, root utilization %v, unavailable %v", got, decoded.DiskUsage, decoded.Details.Unavailable)
			}
			if decoded.Details.Disks[1].Total != decoded.Details.Disks[2].Total ||
				decoded.Details.Disks[1].Filesystem != "btrfs" || decoded.Details.Disks[2].Filesystem != "btrfs" {
				t.Fatal("the fixture must preserve both real Btrfs rows even with an identical capacity")
			}
		})
	}
}

func TestDSMIdentificationAndMountBoundaries(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "synoinfo.conf")
	if isDSMHost(marker) || isDSMHost(dir) {
		t.Fatal("missing file or directory identified as DSM")
	}
	if err := os.WriteFile(marker, []byte("# Synthetic Synology marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isDSMHost(marker) {
		t.Fatal("DSM marker was not recognized")
	}
	for _, target := range []string{
		"/", "/volume1", "/volume12", "/mnt/backup", "/data",
		"/tmp/SynologyAuthService-backup", "/volume1/@appdata/ContainerManager/all_shares_extra/backup",
	} {
		if isDSMInternalMount(target) {
			t.Fatalf("ordinary mount matched DSM filter: %s", target)
		}
	}
	if !isDSMInternalMount("/volume42/@appdata/ContainerManager/all_shares/fixture") {
		t.Fatal("container share mount under a higher volume did not match")
	}
}

func diskMetricsFixture(t *testing.T, mountinfo string, dsm bool) *agentv1.HostMetrics {
	t.Helper()
	dir := t.TempDir()
	for name, contents := range map[string]string{"mountinfo": mountinfo, "filesystems": "nodev\tsysfs\next4\nbtrfs\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.WithValue(t.Context(), common.EnvKey, common.EnvMap{
		common.HostProcEnvKey: dir, common.HostProcMountinfo: filepath.Join(dir, "mountinfo"),
	})
	collector := metricsCollector{dsm: dsm, ignorePartition: func(target, _ string) bool {
		return target == "/fixture-managed"
	}}
	payload := &agentv1.HostMetrics{Details: &agentv1.HostDetails{}}
	usage, err := collector.collectDisks(ctx, payload.Details, func(_ context.Context, target string) (*disk.UsageStat, error) {
		if target == "/" {
			return &disk.UsageStat{Fstype: "ext2/ext3", Total: 8 << 30, Used: 2 << 30, UsedPercent: 25}, nil
		}
		if dsm && isDSMInternalMount(target) {
			return nil, errors.New("DSM internal mount should be skipped before usage is called")
		}
		return &disk.UsageStat{Total: 500 << 30, Used: 150 << 30, UsedPercent: 30}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	payload.DiskUsage = usage
	return payload
}
