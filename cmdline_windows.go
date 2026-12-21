//go:build windows

package shelleditor

import (
	"os/exec"
	"strings"
	"syscall"
)

// setShellCmdLine sets the raw command line of cmd, which runs args via
// cmd.exe. Go's default escaping writes each double quote inside an
// argument as \", which cmd.exe does not understand, so a quoted editor
// path or file path would be mangled. With /S, cmd.exe strips the first
// and last double quotes from the string after /C, and runs the rest as
// written.
func setShellCmdLine(cmd *exec.Cmd, args []string) {
	if !isCmdShell(args) {
		return
	}
	n := len(args)
	var sb strings.Builder
	for _, arg := range args[:n-2] {
		sb.WriteString(syscall.EscapeArg(arg))
		sb.WriteByte(' ')
	}
	sb.WriteString("/S ")
	sb.WriteString(args[n-2])
	sb.WriteString(` "`)
	sb.WriteString(args[n-1])
	sb.WriteString(`"`)

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CmdLine = sb.String()
}
