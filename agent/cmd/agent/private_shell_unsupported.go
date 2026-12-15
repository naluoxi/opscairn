//go:build !linux && !darwin

package main

import "context"

type privateShellResult struct {
	artifact     []byte
	exitCode     int
	outcomeKnown bool
	errorCode    string
	cancelled    bool
}

func runIsolatedShell(context.Context, string, string, []byte, bool) privateShellResult {
	return privateShellResult{exitCode: -1, outcomeKnown: true, errorCode: "private_execution_unsupported"}
}
