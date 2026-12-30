// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netcfg

import (
	"context"
	"sync"
)

// The kernel's word of what changes is kept from applications, which the system tells itself: that interrupt is raised
// from outside (Changed), and goes to all who hear.

var hearers struct {
	sync.Mutex
	of map[*func()]struct{}
}

// Changed says that the network is another.
func Changed() {
	hearers.Lock()
	defer hearers.Unlock()
	for changed := range hearers.of {
		(*changed)()
	}
}

func hearChanges(changed func()) (func(context.Context), error) {
	hearers.Lock()
	defer hearers.Unlock()
	if hearers.of == nil {
		hearers.of = make(map[*func()]struct{})
	}
	hearers.of[&changed] = struct{}{}
	return func(ctx context.Context) {
		<-ctx.Done()
		hearers.Lock()
		defer hearers.Unlock()
		delete(hearers.of, &changed)
	}, nil
}
