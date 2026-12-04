//go:build !linux && !darwin

package main

import "errors"

func checkUpdateIdentity(string, string) error {
	return errors.New("scripted updates require a standard Linux or macOS service installation")
}

func localInstallMethod(string) string { return "" }
