//go:build cgo

package main

/*
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdlib.h>

typedef void (*client_version_fn)(int *, int *, int *, int *, int *);

// Retain the loaded handle until this one-profile worker exits. No credentials
// or network operation is needed to ask OCI for its client version.
static int load_client_version(const char *path, int *version) {
    void *handle = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (handle == NULL) return 0;
    client_version_fn version_fn = (client_version_fn)dlsym(handle, "OCIClientVersion");
    if (version_fn == NULL) {
        dlclose(handle);
        return 0;
    }
    version_fn(&version[0], &version[1], &version[2], &version[3], &version[4]);
    return 1;
}
*/
import "C"

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

func preloadClientVersion(root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(filepath.Join(root, "libclntsh.so"))
	if err != nil || !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("native client path escaped its profile")
	}
	path := C.CString(resolved)
	defer C.free(unsafe.Pointer(path))
	var version [5]C.int
	if C.load_client_version(path, &version[0]) != 1 {
		return "", fmt.Errorf("native client preflight unavailable")
	}
	return fmt.Sprintf("%d.%d.%d.%d.%d", version[0], version[1], version[2], version[3], version[4]), nil
}
