//go:build !windows

package shelleditor

import "os/exec"

// setShellCmdLine does nothing outside Windows, where the args are passed
// to the shell as they are.
func setShellCmdLine(*exec.Cmd, []string) {}
