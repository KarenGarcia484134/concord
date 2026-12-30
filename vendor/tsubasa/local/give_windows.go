// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package local

import (
	"net"

	"golang.org/x/sys/windows"
)

// MaxPath is how long a socket's path may be, in bytes.
const MaxPath = len(windows.RawSockaddrUnix{}.Path) - 1

func listen(path string) (net.Listener, error) { return net.Listen("unix", path) }

// give leaves the socket the permissions of the directory it is in: to connect takes the right to
// write to it, and beside the config that is who may write that. It is for the user besides who
// started the program. Where only an administrator may write, as in Program Files, he is one, and
// said so to start it; but what else he runs, the panel say, is not run as one.
func give(path, config string) error {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GRGW;;;" + me.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil) // and the directory's
}
