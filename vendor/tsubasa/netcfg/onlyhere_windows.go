// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package netcfg

import (
	"context"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// AsksOnlyHere has the system's own resolver, and no other program, ask by the adapter tunName and by none that this
// machine goes out by.
//
// Windows asks for a name at the resolvers of every network that it is in, all at once, and goes by the answer of the one
// with the better metric (smart multi-homed name resolution): with the tunnel's on an adapter of their own
// (SetupDNS), the network that the machine is in is told every name all the same. It is kept from that for as long as
// this process lives: the filtering platform takes away what a dynamic session has set when that is over, however it ends.
//
// What it is kept from it goes on waiting for, up to twelve seconds, where it is told here that there is no such name; and not
// where it is told that there is nothing of the kind (names.Options.NoneIsEmpty). A name without a dot it looks for
// under what each network has its own under, there alone: so it is told to do that here too.
func AsksOnlyHere(tunName string) error {
	onlyHere.Lock()
	defer onlyHere.Unlock()
	if onlyHere.engine != 0 {
		return nil
	}
	client, _, _, err := windows.LookupSID("", `NT SERVICE\Dnscache`)
	if err != nil {
		return err
	}
	who, err := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;CC;;;" + client.String() + ")")
	if err != nil {
		return err
	}
	onlyHere.who = fwpBlob{who.Length(), (*byte)(unsafe.Pointer(who))}
	session := fwpmSession{flags: 1}
	if code, _, _ := procFwpmEngineOpen.Call(0, 10, 0, uintptr(unsafe.Pointer(&session)), uintptr(unsafe.Pointer(&onlyHere.engine))); code != 0 {
		return fmt.Errorf("the filtering platform: %w", windows.Errno(code))
	}
	onlyHere.not = map[uint32]*uint64{}
	changes := Changes(context.Background())
	err = keepIn(tunName)
	go func() {
		for range changes {
			began := time.Now()
			onlyHere.Lock()
			if err := keepIn(tunName); err != nil {
				log.Printf("netcfg: a network that this machine has joined is asked for every name as well: %v", err)
			}
			onlyHere.Unlock()
			time.Sleep(4 * time.Since(began)) // a fifth of a processor at most, whatever comes
		}
	}()
	return err
}

// tunnelIs is what the system says that an adapter of this program's is (tun.Open), and what it has before its number.
const tunnelIs = "tsubasa Tunnel"

func familyOf(a netip.Addr) uint16 {
	if a.Is4() {
		return windows.AF_INET
	}
	return windows.AF_INET6
}

var onlyHere struct { // not on a stack, which may move: the system is given addresses in it as numbers
	sync.Mutex
	engine windows.Handle
	who    fwpBlob            // the resolver
	not    map[uint32]*uint64 // the adapters that it is not to ask by, and what the system knows them by
	in     atomic.Pointer[[]Network]
}

// Networks are those that this machine is in, but for the tunnels of this program; none before AsksOnlyHere.
func Networks() []Network {
	if in := onlyHere.in.Load(); in != nil {
		return *in
	}
	return nil
}

// waysOut are the adapters that this machine goes out by, and those that are hardware: it may at any time.
func waysOut() map[uint32]bool {
	ways, _ := winInterfaceStates()
	for _, to := range []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")} {
		for idx := range winInterfaceMetrics(familyOf(to)) {
			if by, _, ok := winBestRoute(idx, to); ok && by.Bits() == 0 {
				ways[idx] = true
			}
		}
	}
	return ways
}

// keepIn sees to those that there are now.
func keepIn(tunName string) error {
	ways := waysOut()
	for idx, is := range ways {
		if !is || onlyHere.not[idx] != nil {
			continue
		}
		row := winInterface(idx)
		if row.InterfaceLuid == 0 || strings.HasPrefix(windows.UTF16ToString(row.Description[:]), tunnelIs) {
			continue
		}
		luid := row.InterfaceLuid
		when := [...]fwpmCondition{
			{field: fwpUser, value: fwpValue{14, uintptr(unsafe.Pointer(&onlyHere.who))}},
			{field: fwpRemotePort, value: fwpValue{2, 53}},
			{field: fwpInterface, value: fwpValue{4, uintptr(unsafe.Pointer(&luid))}},
		}
		onlyHere.not[idx] = &luid // and so it is not on a stack either
		name, _ := windows.UTF16PtrFromString("yamabiko: names are asked for in the tunnel")
		for _, layer := range []windows.GUID{fwpConnect4, fwpConnect6} {
			filter := fwpmFilter{name: name, layer: layer, weight: fwpValue{1, 15}, conditions: uint32(len(when)), condition: &when[0], action: 0x1001}
			if code, _, _ := procFwpmFilterAdd.Call(uintptr(onlyHere.engine), uintptr(unsafe.Pointer(&filter)), 0, 0); code != 0 {
				return fmt.Errorf("the filtering platform: %w", windows.Errno(code))
			}
		}
	}
	in := networks(ways)
	onlyHere.in.Store(&in)
	var under []string
	for _, n := range in {
		if n.Suffix != "" && !slices.Contains(under, n.Suffix) {
			under = append(under, n.Suffix)
		}
	}
	return searchUnder(tunName, func() { searched.near = strings.Join(under, ",") })
}

var (
	fwpuclnt           = windows.NewLazySystemDLL("fwpuclnt.dll")
	procFwpmEngineOpen = fwpuclnt.NewProc("FwpmEngineOpen0")
	procFwpmFilterAdd  = fwpuclnt.NewProc("FwpmFilterAdd0")

	fwpConnect4   = windows.GUID{Data1: 0xc38d57d1, Data2: 0x05a7, Data3: 0x4c33, Data4: [8]byte{0x90, 0x4f, 0x7f, 0xbc, 0xee, 0xe6, 0x0e, 0x82}} // FWPM_LAYER_ALE_AUTH_CONNECT_V4
	fwpConnect6   = windows.GUID{Data1: 0x4a72393b, Data2: 0x319f, Data3: 0x44bc, Data4: [8]byte{0x84, 0xc3, 0xba, 0x54, 0xdc, 0xb3, 0xb6, 0xb4}} // FWPM_LAYER_ALE_AUTH_CONNECT_V6
	fwpUser       = windows.GUID{Data1: 0xaf043a0a, Data2: 0xb34d, Data3: 0x4f86, Data4: [8]byte{0x97, 0x9c, 0xc9, 0x03, 0x71, 0xaf, 0x6e, 0x66}} // FWPM_CONDITION_ALE_USER_ID
	fwpRemotePort = windows.GUID{Data1: 0xc35a604d, Data2: 0xd22b, Data3: 0x4e1a, Data4: [8]byte{0x91, 0xb4, 0x68, 0xf6, 0x74, 0xee, 0x67, 0x4b}} // FWPM_CONDITION_IP_REMOTE_PORT
	fwpInterface  = windows.GUID{Data1: 0x4cd62a49, Data2: 0x59c3, Data3: 0x4969, Data4: [8]byte{0xb7, 0xf3, 0xbd, 0xa5, 0xd3, 0x28, 0x90, 0xa4}} // FWPM_CONDITION_IP_LOCAL_INTERFACE
)

// As fwpmtypes.h and fwptypes.h have them.
type (
	fwpValue struct { // FWP_VALUE0, and FWP_CONDITION_VALUE0: the value, or where it is
		kind  uint32
		value uintptr
	}
	fwpBlob struct { // FWP_BYTE_BLOB
		size uint32
		data *byte
	}
	fwpmCondition struct { // FWPM_FILTER_CONDITION0
		field windows.GUID
		match uint32 // 0: it is equal
		value fwpValue
	}
	fwpmFilter struct { // FWPM_FILTER0
		key          windows.GUID
		name, about  *uint16
		flags        uint32
		provider     *windows.GUID
		data         fwpBlob
		layer, under windows.GUID
		weight       fwpValue
		conditions   uint32
		condition    *fwpmCondition
		action       uint32 // 0x1001: FWP_ACTION_BLOCK
		callout      windows.GUID
		context      [2]uint64
		reserved     *windows.GUID
		id           uint64
		effective    fwpValue
	}
	fwpmSession struct { // FWPM_SESSION0
		key         windows.GUID
		name, about *uint16
		flags, wait uint32 // 1: FWPM_SESSION_FLAG_DYNAMIC
		process     uint32
		sid         *windows.SID
		user        *uint16
		kernel      int32
	}
)

// They are of the size that the system takes them for, or this does not compile.
const (
	_ = uint(200 - unsafe.Sizeof(fwpmFilter{}))
	_ = uint(unsafe.Sizeof(fwpmFilter{}) - 200)
	_ = uint(40 - unsafe.Sizeof(fwpmCondition{}))
	_ = uint(unsafe.Sizeof(fwpmCondition{}) - 40)
	_ = uint(72 - unsafe.Sizeof(fwpmSession{}))
	_ = uint(unsafe.Sizeof(fwpmSession{}) - 72)
)
