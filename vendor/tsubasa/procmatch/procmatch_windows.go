// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package procmatch

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

// iphlpapi table classes / address families (winternl + iprtrmib.h).
const (
	afInet                = 2  // AF_INET
	afInet6               = 23 // AF_INET6
	tcpTableOwnerPIDAll   = 5  // TCP_TABLE_OWNER_PID_ALL
	udpTableOwnerPID      = 1  // UDP_TABLE_OWNER_PID
	errInsufficientBuffer = 122
)

var (
	modIphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetTCP  = modIphlpapi.NewProc("GetExtendedTcpTable")
	procGetUDP  = modIphlpapi.NewProc("GetExtendedUdpTable")
)

type winMatcher struct{}

// A socket at every IPv6 address that takes IPv4 as well is in both of the tables.
const bothFamilies = false

// The tables have the programs' numbers alone, and whose a number is may have changed by the next.
var programOf = processOf

// Supported reports whether this system has a way to tell which process a
// connection belongs to.
func Supported() bool { return true }

// SeesOthers is for Linux to say: yamabiko is an administrator's here.
func SeesOthers() bool { return true }

// New returns a Windows matcher backed by the OS TCP/UDP connection tables. They say whose each
// connection is, so one of some programs alone (only) costs as much, and there is no asking for one connection.
func New(only ...string) Matcher { return winMatcher{} }

func (winMatcher) Read(...End) (*Table, error) {
	var flows []Flow
	for _, t := range tables {
		buf, err := getExtendedTable(t.proc, t.class, t.family)
		if err != nil && t.family == afInet { // a system with IPv6 taken out has none of those for it
			return nil, fmt.Errorf("%v table: %w", t.proto, err)
		}
		flows = t.rows(flows, buf)
	}
	return NewTable(flows), nil
}

// layout is one of the system's tables, and where a row of it has its fields. Its ends are an address with the port
// behind it, both as they are sent, and the process's number is the last.
type layout struct {
	proc                       *windows.LazyProc
	class, family              uintptr
	proto                      Proto
	size, local, remote, state int
}

var tables = []layout{
	{procGetTCP, tcpTableOwnerPIDAll, afInet, TCP, 24, 4, 12, 0},   // MIB_TCPROW_OWNER_PID
	{procGetUDP, udpTableOwnerPID, afInet, UDP, 12, 0, 0, 0},       // MIB_UDPROW_OWNER_PID
	{procGetTCP, tcpTableOwnerPIDAll, afInet6, TCP, 56, 0, 24, 48}, // MIB_TCP6ROW_OWNER_PID
	{procGetUDP, udpTableOwnerPID, afInet6, UDP, 28, 0, 0, 0},      // MIB_UDP6ROW_OWNER_PID
}

// rows adds those in buf to flows. They are a burst with its length in front, each a beat of t.size bytes; no more are
// read than are there.
func (t *layout) rows(flows []Flow, buf []byte) []Flow {
	if len(buf) < 4 {
		return flows
	}
	n := binary.LittleEndian.Uint32(buf)
	flows = slices.Grow(flows, (len(buf)-4)/t.size)
	for r := buf[4:]; n > 0 && len(r) >= t.size; r, n = r[t.size:], n-1 {
		f := Flow{Proto: t.proto, Process: Process{PID: binary.LittleEndian.Uint32(r[t.size-4:])}}
		f.LocalIP, f.LocalPort = t.end(r[t.local:])
		if t.proto == TCP {
			state := binary.LittleEndian.Uint32(r[t.state:])
			f.RemoteIP, f.RemotePort = t.end(r[t.remote:])
			f.Opening, f.Listening = state == tcpSynSent, state == tcpListen
		}
		flows = append(flows, f)
	}
	return flows
}

// end is the one that b begins with. An IPv6 address has the number of an interface behind it, and then the port.
func (t *layout) end(b []byte) (netip.Addr, uint16) {
	if t.family == afInet6 {
		return netip.AddrFrom16([16]byte(b)), binary.BigEndian.Uint16(b[20:])
	}
	return netip.AddrFrom4([4]byte(b)), binary.BigEndian.Uint16(b[4:])
}

// getExtendedTable calls GetExtended{Tcp,Udp}Table with the grow-buffer dance:
// the first call reports the needed size, then we allocate and read.
func getExtendedTable(proc *windows.LazyProc, tableClass, family uintptr) ([]byte, error) {
	if err := proc.Find(); err != nil {
		return nil, err
	}
	var size uint32
	for try := 0; try < 6; try++ {
		var buf []byte
		var base unsafe.Pointer
		if size > 0 {
			buf = make([]byte, size)
			base = unsafe.Pointer(&buf[0])
		}
		r0, _, _ := proc.Call(
			uintptr(base),
			uintptr(unsafe.Pointer(&size)),
			0, // bOrder = FALSE
			family,
			tableClass,
			0,
		)
		runtime.KeepAlive(buf)
		switch r0 {
		case 0:
			return buf[:size], nil
		case errInsufficientBuffer:
			continue // size now holds the required length; retry
		default:
			return nil, fmt.Errorf("error %d", r0)
		}
	}
	return nil, fmt.Errorf("table kept growing")
}

const (
	tcpListen  = 2 // MIB_TCP_STATE_LISTEN
	tcpSynSent = 3 // MIB_TCP_STATE_SYN_SENT
)

// lifeOf is that of a process, if it may be asked about and runs.
func lifeOf(pid uint32) (l life, ok bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return l, false
	}
	defer windows.CloseHandle(h)
	var began, ended, kernel, user windows.Filetime
	var is windows.PROCESS_BASIC_INFORMATION
	if windows.GetProcessTimes(h, &began, &ended, &kernel, &user) != nil ||
		windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&is), uint32(unsafe.Sizeof(is)), nil) != nil {
		return l, false
	}
	return life{began.Nanoseconds(), uint32(is.InheritedFromUniqueProcessId)}, true
}

// processOf is what it says of a process that may be asked about.
func processOf(pid uint32) Process {
	p := Process{PID: pid, Exe: resolveExe(pid)}
	p.Name = baseName(p.Exe)
	if _, is := interprets(p.Name); is {
		p.Script = scriptIn(p.Name, startedWith(pid))
	}
	return p
}

// startedWith is a process's arguments.
func startedWith(pid uint32) []string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	var size uint32
	_ = windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, nil, 0, &size)
	if size < uint32(unsafe.Sizeof(windows.NTUnicodeString{})) || size > 1<<17 {
		return nil
	}
	b := make([]uint64, size/8+1) // aligned as what is in it
	if windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&b[0]), size, &size) != nil {
		return nil
	}
	args, _ := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&b[0])).String())
	runtime.KeepAlive(b)
	return args
}

// resolveExe returns the full image path for a pid, or "" if it cannot be
// opened (system processes, or insufficient privilege).
func resolveExe(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	const imagePathChars = 1024
	buf := make([]uint16, imagePathChars)
	size := uint32(imagePathChars)
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}
