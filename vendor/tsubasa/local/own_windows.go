// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package local

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// StateDir is %ProgramData%\tsubasa, "" for none: the routes that a run has made are written down there, and what it
// remembers. It is the administrators' and the system's alone, for the next run goes by what it says, and with the
// rights that %ProgramData% gives every user may read there and put files.
var StateDir = sync.OnceValue(func() string {
	dir := os.Getenv("ProgramData")
	if dir == "" {
		return ""
	}
	dir = filepath.Join(dir, "tsubasa")
	if windows.GetCurrentProcessToken().IsElevated() {
		if err := MakeOwn(dir, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"); err != nil {
			log.Printf("local: other users of this machine may write to %s: %v", dir, err)
		}
	}
	return dir
})

// Secure gives an object of the system's the rights that sddl says, and what is in a directory with it that has its rights from there.
func Secure(object string, kind windows.SE_OBJECT_TYPE, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	what := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if strings.HasPrefix(sddl, "D:P") {
		what |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	return windows.SetNamedSecurityInfo(object, kind, what, nil, nil, dacl, nil)
}

// MakeOwn makes dir a directory of the administrators', with rights (SDDL) from its first moment on. One that somebody
// made before is not trusted to be a plain directory, nor what is in it to be ours: an administrator must own it, or
// it is moved out of the way.
func MakeOwn(dir, rights string) error {
	sd, err := windows.SecurityDescriptorFromString("O:BA" + rights)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(dir); err == nil {
		if owned := ownedByAdministrators(dir); !fi.IsDir() || !owned {
			if err := os.Rename(dir, fmt.Sprintf("%s.%d", dir, time.Now().Unix())); err != nil {
				return err
			}
		}
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	if err := windows.CreateDirectory(name, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return Secure(dir, windows.SE_FILE_OBJECT, rights)
}

func ownedByAdministrators(path string) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	return err == nil && (owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) || owner.IsWellKnown(windows.WinLocalSystemSid))
}
