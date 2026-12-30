//go:build !linux

package main

import "context"

func EscapeAppCgroup() {}

func RunDexAsSystem(ctx context.Context, dexPath string, args ...string) string { return "" }

func WatchDirFiles(ctx context.Context, dirs []string, matchFn func(dir, name string) bool, notify chan<- string) {
	<-ctx.Done()
}

func WatchPowerSupplyUevents(ctx context.Context, notify chan<- struct{}) {
	<-ctx.Done()
}
