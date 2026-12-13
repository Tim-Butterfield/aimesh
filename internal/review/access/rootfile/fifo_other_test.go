//go:build !unix

package rootfile

import "errors"

func mkfifo(string) error { return errors.New("no FIFOs on this platform") }
