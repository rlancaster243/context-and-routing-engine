//go:build unix

package telemetry

import (
	"os"
	"syscall"
)

type fileOwner struct {
	uid, gid int
}

func ownership(info os.FileInfo) fileOwner {
	stat := info.Sys().(*syscall.Stat_t)
	return fileOwner{int(stat.Uid), int(stat.Gid)}
}
