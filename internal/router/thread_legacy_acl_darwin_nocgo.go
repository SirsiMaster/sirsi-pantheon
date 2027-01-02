//go:build darwin && !cgo

package router

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"time"
)

// Darwin's documented ls long format marks ACLs with '+' and xattrs with
// '@' (which takes precedence). Refuse either and any ambiguous output. The
// child receives the retained file as fd 3, so it does not reopen a path.
func legacyNoExtendedACL(f *os.File) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ls", "-ldnLe", "/dev/fd/3")
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{f}
	out := &legacyACLResult{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil || out.overflow {
		return false
	}
	b := out.buf.Bytes()
	return len(b) >= 12 && b[0] == '-' && b[10] == ' ' && bytes.Count(b, []byte{'\n'}) == 1 && bytes.HasSuffix(b, []byte(" /dev/fd/3\n"))
}

type legacyACLResult struct {
	buf      bytes.Buffer
	overflow bool
}

func (r *legacyACLResult) Write(p []byte) (int, error) {
	if r.buf.Len()+len(p) > 4096 {
		r.overflow = true
		return len(p), nil
	}
	return r.buf.Write(p)
}
