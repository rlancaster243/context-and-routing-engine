//go:build !unix

package telemetry

import "os"

type fileOwner struct {
	uid, gid int
}

func ownership(os.FileInfo) fileOwner {
	return fileOwner{-1, -1}
}
