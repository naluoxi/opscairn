//go:build !cgo

package main

import "os"

// The control plane remains buildable without CGO. A native worker must be
// compiled separately for its OS/architecture; no silent Thin fallback exists.
func main() { os.Exit(1) }
