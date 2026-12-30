// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package procmatch

import (
	"encoding/binary"
	"io"
	"iter"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// asker finds out whose a few connections are without the tables, which take the kernel milliseconds to
// write. It is asked for each one's socket (sock_diag), and says besides which control group opened that: a
// service's, an application's. The few processes there are looked through for who has it.
type asker struct {
	mu     sync.Mutex
	fd     int            // of sock_diag
	asked  uint32         // so far
	groups int            // where the control groups are; -1: there are none
	last   map[uint64]int // who of a group had what was asked for last
}

// newAsker is nil where the kernel does not say.
func newAsker() *asker {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return nil
	}
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	a := &asker{fd: fd, groups: -1, last: map[uint64]int{}}
	for _, at := range []string{"/sys/fs/cgroup", "/sys/fs/cgroup/unified"} {
		var is unix.Statfs_t
		if unix.Statfs(at, &is) == nil && is.Type == unix.CGROUP2_SUPER_MAGIC {
			a.groups, _ = unix.Open(at, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			break
		}
	}
	// A driver for each protocol, a socket made here to ask about: they are modules of their own, which a router's kernel
	// may be without.
	if t, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}); err == nil {
		defer t.Close()
		if u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}); err == nil {
			defer u.Close()
			nobody := netip.MustParseAddrPort("127.0.0.1:9")
			if a.ask(End{TCP, t.Addr().(*net.TCPAddr).AddrPort(), nobody}, 0).inode != 0 && a.ask(End{UDP, u.LocalAddr().(*net.UDPAddr).AddrPort(), nobody}, 0).inode != 0 {
				return a
			}
		}
	}
	a.close()
	return nil
}

func (a *asker) close() {
	unix.Close(a.fd)
	if a.groups >= 0 {
		unix.Close(a.groups)
	}
}

// opened is a socket as the kernel says of it. state is 0 where there is none, and inode where nobody has it any more.
type opened struct {
	state byte
	inode uint32
	group uint64
}

const (
	tcpSynSent = 2
	tcpListen  = 10
)

// table is what Read has of these connections, by the programs in only alone if there are any. One that has no
// socket here is not in it: it is closed, or is another machine's that this one is the gateway of.
func (a *asker) table(of []End, only []string) *Table {
	a.mu.Lock()
	defer a.mu.Unlock()
	flows, inodes := make([]Flow, 0, len(of)), make([]uint32, 0, len(of))
	want := map[uint64]map[uint32]bool{} // the scoreboard: of which it is not known yet who has them, by their groups
	for _, e := range of {
		s := a.ask(e, 0)
		if s.state == 0 {
			if on := interfaceOf(e.Local.Addr()); on != 0 { // a socket may be bound to that
				s = a.ask(e, on)
			}
		}
		if s.state == 0 {
			continue
		}
		flows = append(flows, Flow{Proto: e.Proto, LocalIP: e.Local.Addr(), LocalPort: e.Local.Port(), RemoteIP: e.Remote.Addr(), RemotePort: e.Remote.Port(),
			Opening: e.Proto == TCP && s.state == tcpSynSent, Listening: e.Proto == TCP && s.state == tcpListen})
		if inodes = append(inodes, s.inode); s.inode == 0 {
			continue
		}
		if want[s.group] == nil {
			want[s.group] = map[uint32]bool{}
		}
		want[s.group][s.inode] = true
	}
	found, left := map[uint32]Process{}, map[uint32]bool{}
	for group, those := range want {
		a.find(those, group, a.inGroup(group), found)
		maps.Copy(left, those)
	}
	if len(left) > 0 { // there are no groups, or who opened it is in another by now
		pids := processes()
		if len(only) > 0 {
			pids = slices.DeleteFunc(pids, func(pid int) bool { return !isOf(processOf(uint32(pid)), only) })
		}
		a.find(left, 0, pids, found)
	}
	for i := range flows {
		flows[i].Process = found[inodes[i]]
	}
	return NewTable(flows)
}

// ask is for the socket that has e: any, or with on one that is bound to no other interface.
func (a *asker) ask(e End, on uint32) (s opened) {
	family, proto := byte(unix.AF_INET), byte(unix.IPPROTO_TCP)
	if e.Local.Addr().Is6() {
		family = unix.AF_INET6
	}
	from, to := e.Local, e.Remote
	if e.Proto == UDP {
		proto, from, to = unix.IPPROTO_UDP, to, from // as it has been asked since there is this
	}
	const head, size, said = unix.SizeofNlMsghdr, unix.SizeofNlMsghdr + 56, 72
	b := make([]byte, 4096)
	n := binary.NativeEndian
	n.PutUint32(b, size)
	n.PutUint16(b[4:], unix.SOCK_DIAG_BY_FAMILY)
	n.PutUint16(b[6:], unix.NLM_F_REQUEST)
	a.asked++
	n.PutUint32(b[8:], a.asked)
	q := b[head:]
	q[0], q[1] = family, proto
	n.PutUint32(q[4:], ^uint32(0)) // in any state
	binary.BigEndian.PutUint16(q[8:], from.Port())
	binary.BigEndian.PutUint16(q[10:], to.Port())
	copy(q[12:28], from.Addr().AsSlice())
	copy(q[28:44], to.Addr().AsSlice())
	n.PutUint32(q[44:], on)
	n.PutUint64(q[48:], ^uint64(0)) // whichever it is
	if unix.Sendto(a.fd, b[:size], 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}) != nil {
		return s
	}
	got := 0
	for {
		var err error
		if got, _, err = unix.Recvfrom(a.fd, b, 0); err != nil || got < head {
			return s
		}
		if n.Uint32(b[8:]) == a.asked { // not an answer that came too late for the one before
			break
		}
	}
	if got < head+said || n.Uint16(b[4:]) != unix.SOCK_DIAG_BY_FAMILY {
		return s
	}
	s.state, s.inode = b[head+1], n.Uint32(b[head+68:])
	const cgroupID = 21 // INET_DIAG_CGROUP_ID, since Linux 5.9
	for rest := b[head+said : got]; len(rest) >= 4; {
		long := int(n.Uint16(rest))
		if long < 4 || long > len(rest) {
			break
		}
		if n.Uint16(rest[2:]) == cgroupID && long >= 12 {
			s.group = n.Uint64(rest[4:])
		}
		rest = rest[min(len(rest), (long+3)&^3):]
	}
	return s
}

// interfaceOf is the number of the interface that has an address; 0: none has.
func interfaceOf(a netip.Addr) uint32 {
	b, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC)
	if err != nil {
		return 0
	}
	all, _ := syscall.ParseNetlinkMessage(b)
	for _, m := range all {
		if m.Header.Type != syscall.RTM_NEWADDR || len(m.Data) < syscall.SizeofIfAddrmsg {
			continue
		}
		attrs, _ := syscall.ParseNetlinkRouteAttr(&m)
		for _, at := range attrs {
			if at.Attr.Type == syscall.IFA_LOCAL || at.Attr.Type == syscall.IFA_ADDRESS && m.Data[0] == syscall.AF_INET6 {
				if has, _ := netip.AddrFromSlice(at.Value); has == a {
					return binary.NativeEndian.Uint32(m.Data[4:]) // struct ifaddrmsg
				}
			}
		}
	}
	return 0
}

// inGroup are the processes in a control group.
func (a *asker) inGroup(id uint64) (pids []int) {
	if a.groups < 0 || id == 0 {
		return nil
	}
	const kernfs = 0xfe // FILEID_KERNFS: a handle is the number of the directory
	dir, err := unix.OpenByHandleAt(a.groups, unix.NewFileHandle(kernfs, binary.NativeEndian.AppendUint64(nil, id)), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC)
	if err != nil {
		return nil
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, "cgroup.procs", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), "cgroup.procs")
	defer f.Close()
	b, _ := io.ReadAll(f)
	return numbers(strings.FieldsSeq(string(b)))
}

// find looks for those of want in what these processes have open: first in what who had the last of the group has,
// and then from the newest on. What it finds it takes out of want, and stops when there is nothing left.
func (a *asker) find(want map[uint32]bool, group uint64, pids []int, found map[uint32]Process) {
	slices.Sort(pids)
	if i, ok := slices.BinarySearch(pids, a.last[group]); ok {
		pids = append(slices.Delete(pids, i, i+1), a.last[group])
	}
	for _, pid := range slices.Backward(pids) {
		if len(want) == 0 {
			return
		}
		has := openedBy(pid, want)
		if len(has) == 0 {
			continue
		}
		p := processOf(uint32(pid))
		for _, inode := range has {
			found[inode] = p
			delete(want, inode)
		}
		if len(a.last) > 1024 {
			clear(a.last)
		}
		a.last[group] = pid
	}
}

// processes are the numbers of all there are.
func processes() []int {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1)
	return numbers(slices.Values(names))
}

func numbers(words iter.Seq[string]) (out []int) {
	for word := range words {
		if n, err := strconv.Atoi(word); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func processOf(pid uint32) Process {
	p, at := Process{PID: pid}, "/proc/"+strconv.Itoa(int(pid))
	if exe, err := os.Readlink(at + "/exe"); err == nil {
		exe = strings.TrimSuffix(exe, " (deleted)")
		p.Exe, p.Name = exe, baseName(exe)
	}
	if _, is := interprets(p.Name); is {
		b, _ := os.ReadFile(at + "/cmdline")
		p.Script = scriptIn(p.Name, strings.Split(string(b), "\x00"))
	}
	return p
}

// isOf says whether p is one of those programs, or of any with none given.
func isOf(p Process, only []string) bool { return len(only) == 0 || slices.ContainsFunc(only, p.Is) }

// lifeOf is that of a process, if it runs.
func lifeOf(pid uint32) (l life, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(int(pid)) + "/stat")
	if err != nil {
		return l, false
	}
	// Its number, its name in brackets, which may have any in it, its state, who started it,
	// and so on; the 22nd is when it began.
	of := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(of) < 20 {
		return l, false
	}
	parent, err1 := strconv.ParseUint(of[1], 10, 32)
	began, err2 := strconv.ParseInt(of[19], 10, 64)
	return life{began, uint32(parent)}, err1 == nil && err2 == nil
}

// openedBy is which of these sockets a process has open.
func openedBy(pid int, want map[uint32]bool) (has []uint32) {
	dir, err := os.Open("/proc/" + strconv.Itoa(pid) + "/fd")
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(-1)
	raw, err := dir.SyscallConn()
	if err != nil {
		return nil
	}
	_ = raw.Control(func(fd uintptr) {
		const socket = "socket:["
		var b [64]byte
		for _, name := range names {
			n, err := unix.Readlinkat(int(fd), name, b[:])
			if err != nil || n <= len(socket) || string(b[:len(socket)]) != socket {
				continue
			}
			if inode, err := strconv.ParseUint(string(b[len(socket):n-1]), 10, 32); err == nil && want[uint32(inode)] {
				has = append(has, uint32(inode))
			}
		}
	})
	return has
}
