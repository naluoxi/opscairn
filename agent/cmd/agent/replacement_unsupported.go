//go:build !linux && !darwin && !windows

package main

import "errors"

func checkLocalIdentity(string) error {
	return errors.New("automatic identity checks and recovery require the Linux installer on this platform")
}

func preflightReplacement(string, string, string) error {
	return errors.New("automatic recovery requires the Linux installer on this platform")
}

func beginReplacement(string, string, string) (string, error) {
	return "", errors.New("automatic recovery requires the Linux installer on this platform")
}

func finishReplacement(string, string) error {
	return errors.New("automatic recovery requires the Linux installer on this platform")
}

func replacementMarker(statePath string) string { return statePath + ".replacement-attempt.json" }
