//go:build !linux && !darwin

package main

func runUpdateGuard() {}

func (o *updateOptions) acquireLock() (func(), error) {
	return acquireIdentityLock(o.statePath)
}

func (o *updateOptions) updater() remoteUpdater { return nil }
