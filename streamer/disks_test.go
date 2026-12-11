package main

import (
	"reflect"
	"testing"
)

// every real disk mounted (GitHub #13): a VOD RAID under /mnt and a disk with a space in its path count, a disk mounted
// twice (bind) once; memory, system, container and snap filesystems and a small boot partition do not
func TestDisksOf(t *testing.T) {
	const gb = uint64(1) << 30
	mounts := `/dev/md0 /mnt/vod\040store xfs rw 0 0
/dev/nvme0n1p2 / ext4 rw,relatime 0 0
tmpfs /run tmpfs rw 0 0
proc /proc proc rw 0 0
/dev/nvme0n1p1 /boot/efi vfat rw 0 0
overlay /var/lib/docker/overlay2/x/merged overlay rw 0 0
/dev/loop3 /snap/core/1 squashfs ro 0 0
/dev/nvme0n1p2 /var/lib/nexpanel/bind ext4 rw 0 0
nas:/export /home/media nfs4 rw 0 0`
	fs := map[string][3]uint64{"/mnt/vod store": {35000 * gb, 1200 * gb, 7}, "/": {1900 * gb, 116 * gb, 1}, "/boot/efi": {gb / 2, gb / 10, 2},
		"/var/lib/nexpanel/bind": {1900 * gb, 116 * gb, 1}, "/home/media": {8000 * gb, 4000 * gb, 9}, "/run": {8 * gb, gb, 3}}
	stat := func(p string) (uint64, uint64, string, bool) {
		v, ok := fs[p]
		return v[0], v[1], string(rune('a' + v[2])), ok
	}
	got := disksOf(mounts, stat)
	want := []diskUse{{"/", "ext4", 1900 * gb, 116 * gb}, {"/home/media", "nfs4", 8000 * gb, 4000 * gb}, {"/mnt/vod store", "xfs", 35000 * gb, 1200 * gb}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("disks %+v\nwant %+v", got, want)
	}
}

// the server's own disks, read for real: the total adds them up
func TestDiskStatsHere(t *testing.T) {
	st := map[string]any{}
	diskStats(st)
	d, _ := st["disks"].([]diskUse)
	var sum uint64
	for _, x := range d {
		sum += x.Total
	}
	if len(d) == 0 || st["disk_total"] != sum {
		t.Fatalf("disks %+v total %v", d, st["disk_total"])
	}
	t.Logf("%+v", d)
}
