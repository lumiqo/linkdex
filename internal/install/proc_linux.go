//go:build linux

package install

import (
	"os/exec"
	"syscall"
)

// Installers run in their own process group so a timeout or interrupt can stop
// them together with every child. They also die with linkdex itself.
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
