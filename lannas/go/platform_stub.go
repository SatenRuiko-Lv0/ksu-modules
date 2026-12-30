//go:build !linux

package main

import "context"

func EscapeAppCgroup() {}

func WatchDirFiles(ctx context.Context, dirs []string, matchFn func(dir, name string) bool, notify chan<- string) {
	<-ctx.Done()
}
