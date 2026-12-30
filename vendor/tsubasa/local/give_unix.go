// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build unix

package local

import (
	"net"
	"os"
	"syscall"
)

// MaxPath is how long a socket's path may be, in bytes.
const MaxPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// listen opens the socket for the program itself alone: who is there before it is given has got
// in, whatever it is given to.
func listen(path string) (net.Listener, error) {
	defer syscall.Umask(syscall.Umask(0o077))
	return net.Listen("unix", path)
}

// give gives the socket to the config file's owner, and to its group where the group may write
// that too. With no such file it is whose the program is, and so where the file is root's, whom
// the system lets in everywhere.
func give(path, config string) error {
	mode, uid, gid := os.FileMode(0o600), os.Geteuid(), os.Getegid()
	if fi, err := os.Stat(config); err == nil {
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != 0 {
			uid = int(st.Uid)
		}
		if fi.Mode()&0o020 != 0 {
			mode, gid = 0o660, int(st.Gid)
		}
	}
	if uid != os.Geteuid() || gid != os.Getegid() {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return os.Chmod(path, mode)
}
