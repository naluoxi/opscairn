//go:build !linux && !darwin && !windows

package main

import "errors"

func acquireIdentityLock(string) (func(), error) {
	return nil, errors.New("当前系统不支持 Agent 身份目录锁")
}
