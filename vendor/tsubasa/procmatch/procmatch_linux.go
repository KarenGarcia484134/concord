// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package procmatch

import (
	"errors"
	"fmt"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

type linuxMatcher struct {
	only []string // the programs it is of; none: every one
}

// A socket at every IPv6 address takes IPv4 as well.
const bothFamilies = true

var programOf func(pid uint32) Process // the table has them whole

// Supported reports whether this system has a way to tell which process a
// connection belongs to.
func Supported() bool { return true }

// SeesOthers reports whether this process may read what the processes of other
// users have open. One that may not finds their connections and no owner to them.
func SeesOthers() bool {
	var data [2]unix.CapUserData
	if err := unix.Capget(&unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}, &data[0]); err != nil {
		return true // not known: nothing to warn of
	}
	has := func(c uint) bool { return data[0].Effective&(1<<c) != 0 }
	return has(unix.CAP_SYS_PTRACE) && (has(unix.CAP_DAC_READ_SEARCH) || has(unix.CAP_DAC_OVERRIDE))
}

// New returns a Linux matcher backed by /proc socket and process tables. What each process has open
// is most of what there is to read, and is read of the programs in only alone where there are any.
func New(only ...string) Matcher { return &linuxMatcher{only: only} }

// theAsker is asked for single connections; nil where the kernel does not answer that.
var theAsker = sync.OnceValue(newAsker)

func (m *linuxMatcher) Read(of ...End) (*Table, error) {
	if len(of) > 0 {
		if a := theAsker(); a != nil {
			return a.table(of, m.only), nil
		}
	}
	var sockets []procSocket
	var readErrs []error
	readAny := false
	for _, table := range []struct {
		path  string
		proto Proto
	}{
		{"/proc/net/tcp", TCP}, {"/proc/net/tcp6", TCP},
		{"/proc/net/udp", UDP}, {"/proc/net/udp6", UDP},
	} {
		data, err := os.ReadFile(table.path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				readErrs = append(readErrs, fmt.Errorf("%s: %w", table.path, err))
			}
			continue
		}
		readAny = true
		sockets = append(sockets, parseProcNet(string(data), table.proto)...)
	}
	if !readAny {
		if err := errors.Join(readErrs...); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("no /proc socket tables found")
	}
	owners := procSocketOwners(sockets, m.only)
	flows := make([]Flow, 0, len(sockets))
	for _, socket := range sockets {
		flows = append(flows, Flow{
			Proto: socket.proto, LocalIP: socket.local.Addr(), LocalPort: socket.local.Port(),
			RemoteIP: socket.remote.Addr(), RemotePort: socket.remote.Port(),
			Opening:   socket.proto == TCP && socket.state == "02", // TCP_SYN_SENT
			Listening: socket.proto == TCP && socket.state == "0A",
			Process:   owners[uint32(socket.inode)],
		})
	}
	return NewTable(flows), nil
}

// procSocketOwners says whose the sockets are, of the programs in only alone if there are any.
func procSocketOwners(sockets []procSocket, only []string) map[uint32]Process {
	want, owners := make(map[uint32]bool, len(sockets)), make(map[uint32]Process, len(sockets))
	for _, socket := range sockets {
		want[uint32(socket.inode)] = true
	}
	for _, pid := range processes() {
		p := processOf(uint32(pid))
		if !isOf(p, only) {
			continue
		}
		for _, inode := range openedBy(pid, want) {
			if _, exists := owners[inode]; !exists {
				owners[inode] = p
			}
		}
	}
	return owners
}
