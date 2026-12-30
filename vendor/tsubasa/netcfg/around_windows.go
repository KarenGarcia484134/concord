// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"net/netip"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// hearingRoutes is who is told of routes, as hearing is of changes.
var hearingRoutes sync.Map // uintptr -> *func(netip.Prefix, bool)

var onRoute = sync.OnceValue(func() uintptr {
	return callback(func(who uintptr, row *windows.MibIpForwardRow2, kind uintptr) uintptr {
		if f, ok := hearingRoutes.Load(who); ok && row != nil && kind == windows.MibAddInstance {
			if to, ok := addrOf(&row.DestinationPrefix.Prefix); ok {
				gw, ok := addrOf(&row.NextHop)
				if p := netip.PrefixFrom(to, int(row.DestinationPrefix.PrefixLength)); p.IsValid() {
					(*f.(*func(netip.Prefix, bool)))(p.Masked(), ok && !gw.IsUnspecified())
				}
			}
		}
		return 0
	})
})

// hearRoutes has each told of every route that comes into the table, and whether it is by a
// gateway.
func hearRoutes(each func(p netip.Prefix, byGateway bool), _ func()) (func(context.Context), error) {
	who, h := &each, windows.Handle(0)
	hearingRoutes.Store(uintptr(unsafe.Pointer(who)), who)
	if err := windows.NotifyRouteChange2(windows.AF_UNSPEC, onRoute(), unsafe.Pointer(who), false, &h); err != nil {
		hearingRoutes.Delete(uintptr(unsafe.Pointer(who)))
		return nil, err
	}
	return func(ctx context.Context) {
		<-ctx.Done()
		_ = windows.CancelMibChangeNotify2(h) // waits for a call under way
		hearingRoutes.Delete(uintptr(unsafe.Pointer(who)))
	}, nil
}
