package personalspace

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ebitengine/purego"
	wire "github.com/naluoxi/opscairn/proto/personalspace"
	"golang.org/x/sys/unix"
)

const darwinSMBFlags = unix.MNT_DONTBROWSE | unix.MNT_NOSUID | unix.MNT_NODEV | unix.MNT_NOEXEC

type darwinMountRequest struct {
	ID       string
	Share    string
	Username string
	Password string
	Port     int
	Expiry   int64
}

// DarwinMountCommand runs in a bounded child of the Agent because NetFS's
// synchronous call can block. The request, including credentials, uses stdin.
func DarwinMountCommand(args []string) int {
	if len(args) != 2 || !wire.ValidDarwinPath(args[1], filepath.Base(args[1])) {
		return 1
	}
	path := args[1]
	switch args[0] {
	case "unmount":
		err := unix.Unmount(path, 0)
		if err == nil {
			return 0
		}
		if errors.Is(err, unix.EBUSY) {
			return int(unix.EBUSY)
		}
	case "mount":
		var req darwinMountRequest
		if json.NewDecoder(io.LimitReader(os.Stdin, 8192)).Decode(&req) != nil || req.ID != filepath.Base(path) ||
			req.Port < 1024 || req.Port > 65535 || req.asMount().Validate(time.Now()) != nil {
			return 1
		}
		if mountSMBWithNetFS(path, req) {
			return 0
		}
	}
	return 1
}

func (r darwinMountRequest) asMount() wire.Mount {
	return wire.Mount{ID: r.ID, Share: r.Share, Username: r.Username, Password: r.Password, ExpiresAtUnix: r.Expiry}
}

func mountSMBWithNetFS(path string, req darwinMountRequest) bool {
	const frameworks = "/System/Library/Frameworks/"
	cf, err := purego.Dlopen(frameworks+"CoreFoundation.framework/CoreFoundation", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return false
	}
	defer purego.Dlclose(cf)
	netfs, err := purego.Dlopen(frameworks+"NetFS.framework/NetFS", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return false
	}
	defer purego.Dlclose(netfs)
	trueSymbol, err := purego.Dlsym(cf, "kCFBooleanTrue")
	if err != nil {
		return false
	}
	var readPointer func(*uintptr, uintptr, uintptr) uintptr
	purego.RegisterLibFunc(&readPointer, purego.RTLD_DEFAULT, "memcpy")
	var trueValue uintptr
	readPointer(&trueValue, trueSymbol, strconv.IntSize/8)
	keyCallbacks, err := purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks")
	if err != nil {
		return false
	}
	valueCallbacks, err := purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks")
	if err != nil {
		return false
	}
	var (
		cfString  func(uintptr, string, uint32) uintptr
		fileURL   func(uintptr, uintptr, int, bool) uintptr
		createURL func(uintptr, uintptr, uintptr) uintptr
		cfNumber  func(uintptr, int, *int32) uintptr
		newDict   func(uintptr, int, uintptr, uintptr) uintptr
		setValue  func(uintptr, uintptr, uintptr)
		release   func(uintptr)
		mountURL  func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, *uintptr) int32
	)
	purego.RegisterLibFunc(&cfString, cf, "CFStringCreateWithCString")
	purego.RegisterLibFunc(&fileURL, cf, "CFURLCreateWithFileSystemPath")
	purego.RegisterLibFunc(&createURL, cf, "CFURLCreateWithString")
	purego.RegisterLibFunc(&cfNumber, cf, "CFNumberCreate")
	purego.RegisterLibFunc(&newDict, cf, "CFDictionaryCreateMutable")
	purego.RegisterLibFunc(&setValue, cf, "CFDictionarySetValue")
	purego.RegisterLibFunc(&release, cf, "CFRelease")
	purego.RegisterLibFunc(&mountURL, netfs, "NetFSMountURLSync")

	stringRef := func(s string) uintptr {
		const utf8 = 0x08000100
		return cfString(0, s, utf8)
	}
	host := net.JoinHostPort("127.0.0.1", strconv.Itoa(req.Port))
	urlText := stringRef("smb://" + host + "/" + req.Share)
	pathText := stringRef(path)
	user, password := stringRef(req.Username), stringRef(req.Password)
	url := createURL(0, urlText, 0)
	mountDir := fileURL(0, pathText, 0, true)
	openOptions := newDict(0, 0, keyCallbacks, valueCallbacks)
	mountOptions := newDict(0, 0, keyCallbacks, valueCallbacks)
	flags := int32(darwinSMBFlags)
	const cfNumberSInt32 = 3
	flagValue := cfNumber(0, cfNumberSInt32, &flags)
	noUI := stringRef("NoUI")

	refs := []uintptr{urlText, pathText, user, password, url, mountDir, openOptions, mountOptions, flagValue, noUI}
	for _, ref := range refs {
		if ref == 0 {
			return false // The short-lived helper releases its address space on exit.
		}
	}
	defer func() {
		for _, ref := range refs {
			release(ref)
		}
	}()
	option := func(dict uintptr, key string, value uintptr) {
		ref := stringRef(key)
		setValue(dict, ref, value)
		release(ref)
	}
	option(openOptions, "UIOption", noUI)
	option(openOptions, "AllowLoopback", trueValue)
	option(openOptions, "ForceNewSession", trueValue)
	option(openOptions, "NoUserPreferences", trueValue)
	option(mountOptions, "UIOption", noUI)
	option(mountOptions, "MountAtMountDir", trueValue)
	option(mountOptions, "MountFlags", flagValue)
	option(mountOptions, "SoftMount", trueValue)

	var mountpoints uintptr
	code := mountURL(url, mountDir, user, password, openOptions, mountOptions, &mountpoints)
	if mountpoints != 0 {
		release(mountpoints)
	}
	return code == 0
}
