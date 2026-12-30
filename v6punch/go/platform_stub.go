//go:build !linux

package main

import (
	"context"
	"net"
	"syscall"
)

func makeSockControl(mark int, v6Only bool, reusePort bool) func(network, address string, c syscall.RawConn) error {
	return nil
}

func WatchConfigFile(ctx context.Context, path string, notify chan<- struct{}) {
	<-ctx.Done()
}

func WatchIPv6AddrChanges(ctx context.Context, notify chan<- struct{}) {
	<-ctx.Done()
}

func escapeAppCgroup() {}

func setTCPUserTimeout(c net.Conn, ms int) {}
