// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows && !linux

package procmatch

// stubMatcher knows nobody: a rule about a program is refused before it is asked (Supported).
type stubMatcher struct{}

// Supported reports whether this system has a way to tell which process a
// connection belongs to. Here there is none: a caller that was asked to route
// by application says so instead of running with a matcher that finds nothing.
func Supported() bool { return false }

// SeesOthers is for Linux to say.
func SeesOthers() bool { return true }

// New returns a no-op matcher until this platform's backend is implemented.
func New(...string) Matcher { return stubMatcher{} }

func (stubMatcher) Read(...End) (*Table, error) { return NewTable(nil), nil }

const bothFamilies = true

var programOf func(pid uint32) Process

func lifeOf(uint32) (life, bool) { return life{}, false }

func processOf(uint32) Process { return Process{} }
