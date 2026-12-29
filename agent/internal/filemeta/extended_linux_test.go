package filemeta

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestOverreportedXattrListSize(t *testing.T) {
	// On DSM, both plain files and files with only an inherited ACL can
	// advertise 55 bytes while returning no attribute names.
	for _, tc := range []struct {
		name    string
		listErr error
		aclErr  error
		want    bool
		wantErr error
	}{
		{name: "linux mode", aclErr: unix.EOPNOTSUPP},
		{name: "absent", aclErr: unix.ENODATA},
		{name: "inherited ACL", want: true},
		{name: "ACL unreadable", aclErr: unix.EACCES, wantErr: unix.EACCES},
		{name: "list grew", listErr: unix.ERANGE, wantErr: unix.ERANGE},
		{name: "list unreadable", listErr: unix.EIO, wantErr: unix.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(fd int, buf []byte) (int, error) {
				if buf == nil {
					return 55, nil
				}
				if fd != 7 || len(buf) < 55 {
					t.Fatal("expected a buffered read on the original descriptor")
				}
				return 0, tc.listErr
			}
			get := func(fd int, name string, buf []byte) (int, error) {
				if fd != 7 || name != "system.syno_acl_inherit" || tc.listErr != nil {
					t.Fatal("unexpected ACL probe")
				}
				if tc.aclErr != nil {
					return -1, tc.aclErr
				}
				return 64, nil
			}
			if got, err := hasExtended(7, list, get); got != tc.want || err != tc.wantErr {
				t.Fatalf("got (%v, %v), want (%v, %v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
