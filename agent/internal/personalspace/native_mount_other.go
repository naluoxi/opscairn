//go:build !darwin

package personalspace

func DarwinMountCommand(_ []string) int { return 1 }
