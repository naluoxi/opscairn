//go:build !windows

package main

import "context"

func runAsService(func(context.Context)) bool { return false }
