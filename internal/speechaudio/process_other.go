//go:build !windows

package speechaudio

import "os/exec"

func hideEncoderWindow(*exec.Cmd) {}
