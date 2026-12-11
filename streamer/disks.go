package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Servers' disks (GitHub #13): every real disk mounted, not only "/" (a VOD storage mounted apart, a RAID under /mnt):
// memory, system, container and snap filesystems are left out, a disk mounted twice counts once, boot partitions under
// 1 GB are not storage. disk_total / disk_used: all of them together; disks: each one
var diskSkipFS = map[string]bool{"proc": true, "sysfs": true, "devtmpfs": true, "devpts": true, "tmpfs": true, "ramfs": true, "cgroup": true,
	"cgroup2": true, "pstore": true, "bpf": true, "securityfs": true, "debugfs": true, "tracefs": true, "configfs": true, "fusectl": true,
	"mqueue": true, "hugetlbfs": true, "autofs": true, "binfmt_misc": true, "rpc_pipefs": true, "nsfs": true, "overlay": true, "squashfs": true,
	"efivarfs": true, "selinuxfs": true, "nfsd": true, "iso9660": true, "fuse.lxcfs": true, "fuse.gvfsd-fuse": true, "fuse.portal": true,
	"fuse.snapfuse": true, "zram": true}

type diskUse struct {
	Path  string `json:"path"`
	FS    string `json:"fs"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
}

type statfsFn func(path string) (total, used uint64, id string, ok bool)

// disksOf: the disks listed in /proc/mounts text, "/" first then by path
func disksOf(mounts string, stat statfsFn) []diskUse {
	seen := map[string]bool{}
	var out []diskUse
	for _, l := range strings.Split(mounts, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || diskSkipFS[f[2]] {
			continue
		}
		p := strings.ReplaceAll(f[1], `\040`, " ")
		total, used, id, ok := stat(p)
		if !ok || total < 1<<30 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, diskUse{Path: p, FS: f[2], Total: total, Used: used})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path == "/" || out[j].Path != "/" && out[i].Path < out[j].Path })
	return out
}

var diskHung sync.Map // mount point -> when its statfs did not answer (a network disk down): not asked again for 10 min

// statfsQuick: a network disk that does not answer never holds the heartbeat
func statfsQuick(p string) (total, used uint64, id string, ok bool) {
	if t, hung := diskHung.Load(p); hung && time.Since(t.(time.Time)) < 10*time.Minute {
		return 0, 0, "", false
	}
	type res struct {
		s  syscall.Statfs_t
		ok bool
	}
	ch := make(chan res, 1)
	go func() {
		var s syscall.Statfs_t
		err := syscall.Statfs(p, &s)
		ch <- res{s, err == nil}
	}()
	select {
	case r := <-ch:
		if !r.ok || r.s.Blocks == 0 {
			return 0, 0, "", false
		}
		bs := uint64(r.s.Bsize)
		total = r.s.Blocks * bs
		used = total - r.s.Bavail*bs // the space left to the server's programs, as before
		return total, used, fmt.Sprint(r.s.Fsid.X__val, r.s.Blocks), true
	case <-time.After(time.Second):
		diskHung.Store(p, time.Now())
		return 0, 0, "", false
	}
}

func diskStats(st map[string]any) {
	b, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	disks := disksOf(string(b), statfsQuick)
	var total, used uint64
	for _, d := range disks {
		total += d.Total
		used += d.Used
	}
	if len(disks) == 0 {
		if t, u, _, ok := statfsQuick("/"); ok {
			total, used = t, u
			disks = []diskUse{{Path: "/", Total: t, Used: u}}
		}
	}
	if len(disks) > 0 {
		st["disk_total"], st["disk_used"], st["disks"] = total, used, disks
	}
}
