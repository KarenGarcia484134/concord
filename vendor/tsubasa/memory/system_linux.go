// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memory

import (
	"fmt"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
)

// sockets is tcp_mem's first number, or what the kernel makes of the machine's memory for it: that is not shown to who has a network
// namespace of their own.
func sockets(root string) int64 {
	var pages int64
	if b, err := os.ReadFile(root + "/proc/sys/net/ipv4/tcp_mem"); err == nil {
		if _, err := fmt.Sscan(string(b), &pages); err == nil {
			return pages * int64(os.Getpagesize())
		}
	}
	var is syscall.Sysinfo_t
	_ = syscall.Sysinfo(&is)
	return int64(uint64(is.Totalram)*uint64(is.Unit)) / 64 * 3
}

// installed goes by the control groups that the process is in and by the machine, whose files are under root. (A server
// at its limit was not always killed. With no swap its own code is what the kernel takes back, and reads
// again: for 100 s it did next to nothing, and let nobody in.)
func installed(root string) (left func() int64, most int64) {
	read := func(file string) string {
		b, _ := os.ReadFile(root + file)
		return strings.TrimSpace(string(b))
	}
	of := func(file, name string) (n int64) { // the number behind a name, in lines of them
		_, rest, _ := strings.Cut("\n"+read(file), "\n"+name)
		if f := strings.Fields(rest); len(f) > 0 {
			n, _ = strconv.ParseInt(f[0], 10, 64)
		}
		return n
	}
	most = math.MaxInt64
	if n := of("/proc/meminfo", "MemTotal:"); n > 0 {
		most = n << 10
	}
	within := map[string]int64{} // the groups that are held to something, and to what
	for _, line := range strings.Split(read("/proc/self/cgroup"), "\n") {
		at, ok := strings.CutPrefix(line, "0::") // version 2's
		for ; ok; at = path.Dir(at) {
			dir := path.Join("/sys/fs/cgroup", at)
			for _, file := range []string{"/memory.max", "/memory.high"} {
				if n, err := strconv.ParseInt(read(dir+file), 10, 64); err == nil && (within[dir] == 0 || n < within[dir]) {
					within[dir], most = n, min(most, n)
				}
			}
			ok = at != "/" && at != "."
		}
	}
	if most == math.MaxInt64 {
		return nil, 0
	}
	return func() int64 {
		n := int64(math.MaxInt64)
		if kb := of("/proc/meminfo", "MemAvailable:"); kb > 0 {
			n = kb << 10
		}
		for dir, most := range within { // what files take of it is there for whoever asks
			n = min(n, most-of(dir+"/memory.current", "")+of(dir+"/memory.stat", "inactive_file ")+of(dir+"/memory.stat", "active_file "))
		}
		return n
	}, most
}
