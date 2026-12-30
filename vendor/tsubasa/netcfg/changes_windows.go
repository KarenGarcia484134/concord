// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// hearing is who is told of changes, by the address the system gives back
// with each. The callback is one for all: the runtime never frees any.
var hearing sync.Map // uintptr -> *func()

// callback is windows.NewCallback, and has a thread wait in the system for good. Without one, on one processor, the runtime
// (Go 1.27) takes two calls that the system makes at once for a deadlock, and ends the program: what the first of them ran by
// is not free as soon as it has returned, and of the threads none is counted as running.
func callback(f any) uintptr {
	go windows.WaitForSingleObject(windows.CurrentProcess(), windows.INFINITE)
	return windows.NewCallback(f)
}

var onChange = sync.OnceValue(func() uintptr {
	return callback(func(who, row, kind uintptr) uintptr {
		if f, ok := hearing.Load(who); ok {
			(*f.(*func()))()
		}
		return 0
	})
})

func hearChanges(changed func()) (func(context.Context), error) {
	who := &changed
	hearing.Store(uintptr(unsafe.Pointer(who)), who)
	var held []windows.Handle
	stop := func() {
		for _, h := range held {
			_ = windows.CancelMibChangeNotify2(h) // waits for a call under way
		}
		hearing.Delete(uintptr(unsafe.Pointer(who)))
	}
	for _, notify := range []func(uint16, uintptr, unsafe.Pointer, bool, *windows.Handle) error{
		windows.NotifyIpInterfaceChange, windows.NotifyUnicastIpAddressChange, windows.NotifyRouteChange2,
	} {
		var h windows.Handle
		if err := notify(windows.AF_UNSPEC, onChange(), unsafe.Pointer(who), false, &h); err != nil {
			stop()
			return nil, err
		}
		held = append(held, h)
	}
	return func(ctx context.Context) {
		<-ctx.Done()
		stop()
	}, nil
}
