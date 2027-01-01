//go:build !windows

package main

import (
	"context"
	"os/exec"
	"syscall"
)

func hideWindow(*exec.Cmd) {}

func ping(ctx context.Context, host string) bool {
	return exec.CommandContext(ctx, "ping", "-c", "2", host).Run() == nil
}

func openBrowser(url string) { exec.Command("xdg-open", url).Start() }
func openFolder(p string)    { exec.Command("xdg-open", p).Start() }

func freeSpace(dir string) (int64, bool) {
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return 0, false
	}
	return int64(s.Bavail) * int64(s.Bsize), true
}
