// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package netcfg

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The rules by which Windows chooses whom to ask for a name (the Name Resolution
// Policy Table), and the key of ours. A rule outlives who made it: with one key
// for all runs, what a run that was killed left is replaced or taken out by the
// next.
const (
	nrptRules  = `SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig`
	nrptPolicy = `SOFTWARE\Policies\Microsoft\Windows NT\DNSClient\DnsPolicyConfig`
	nrptOurs   = nrptRules + `\{6f0a3f5e-6b1c-4a53-9d0e-79616d616269}`

	nrptOverride = 8 // ConfigOptions: ask GenericDNSServers
)

// SetNames has the system ask server for the names under suffix, and for no others, and
// try a name without a dot with it; the zero server undoes it.
func SetNames(tunName, suffix string, server netip.Addr) error {
	if !server.IsValid() {
		_ = searchUnder(tunName, func() { searched.mesh = "" })
		err := registry.DeleteKey(registry.LOCAL_MACHINE, nrptOurs)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		flushDNS()
		return err
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, nrptPolicy, registry.ENUMERATE_SUB_KEYS); err == nil {
		defer k.Close()
		if rules, _ := k.ReadSubKeyNames(1); len(rules) > 0 {
			return errors.New("netcfg: a group policy says whom this machine asks for names, and no other rule holds beside it")
		}
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, nrptOurs, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer flushDNS()
	return errors.Join(
		k.SetDWordValue("Version", 2),
		k.SetStringsValue("Name", []string{"." + suffix}),
		k.SetStringValue("GenericDNSServers", server.String()),
		k.SetDWordValue("ConfigOptions", nrptOverride),
		k.Close(),
		searchUnder(tunName, func() { searched.mesh = suffix }))
}

// dnsSettings is DNS_INTERFACE_SETTINGS.
type dnsSettings struct {
	version             uint32
	flags               uint64
	domain              *uint16
	nameServer          *uint16
	searchList          *uint16
	registrationEnabled uint32
	registerAdapterName uint32
	enableLLMNR         uint32
	queryAdapterName    uint32
	profileNameServer   *uint16
}

const dnsSettingSearchList = 4 // DNS_SETTING_SEARCHLIST

// searched is what Windows tries a name without a dot under in the tunnel: that of a network of the owner's machines, and
// those of the networks that the machine is in, with a comma between them (AsksOnlyHere).
var searched struct {
	sync.Mutex
	mesh, near string
}

// searchUnder does what set says, for as long as the adapter named tun is there.
func searchUnder(tun string, set func()) error {
	searched.Lock()
	defer searched.Unlock()
	was := searched.mesh + "," + searched.near
	set()
	is := searched.mesh + "," + searched.near
	if is == was {
		return nil
	}
	list, err := windows.UTF16PtrFromString(strings.Trim(is, ","))
	if err != nil {
		return err
	}
	return interfaceDNS("SetInterfaceDnsSettings", tun, &dnsSettings{version: 1, flags: dnsSettingSearchList, searchList: list})
}

// interfaceDNS calls the function of that name, which Windows has since version 1809, for
// the adapter named tun.
func interfaceDNS(name, tun string, s *dnsSettings) error {
	p := windows.NewLazySystemDLL("iphlpapi.dll").NewProc(name)
	if err := p.Find(); err != nil {
		return err
	}
	id, err := adapterGUID(tun)
	if err != nil {
		return err
	}
	args := []uintptr{uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(s))} // as x64 passes a structure of that size
	if runtime.GOARCH == "arm64" {
		in := (*[2]uintptr)(unsafe.Pointer(&id))
		args = []uintptr{in[0], in[1], args[1]}
	}
	r, _, _ := p.Call(args...)
	runtime.KeepAlive(&id)
	runtime.KeepAlive(s)
	if r != 0 {
		return fmt.Errorf("%s: %w", name, windows.Errno(r))
	}
	return nil
}

// adapterGUID is how the system knows the adapter named tun.
func adapterGUID(tun string) (id windows.GUID, err error) {
	is := fmt.Errorf("netcfg: there is no adapter named %q", tun)
	err = adapters(windows.GAA_FLAG_SKIP_DNS_SERVER, func(aa *windows.IpAdapterAddresses) bool {
		if windows.UTF16PtrToString(aa.FriendlyName) != tun {
			return false
		}
		id, is = windows.GUIDFromString(windows.BytePtrToString(aa.AdapterName))
		return true
	})
	return id, errors.Join(err, is)
}

// ForgetNames has the system forget the answers it holds: that there is no such name, say.
func ForgetNames() { flushDNS() }

func flushDNS() {
	if p := windows.NewLazySystemDLL("dnsapi.dll").NewProc("DnsFlushResolverCache"); p.Find() == nil {
		_, _, _ = p.Call()
	}
}
