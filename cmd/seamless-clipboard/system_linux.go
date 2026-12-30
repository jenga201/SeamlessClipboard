package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func attachConsole() {}

func installPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "seamless-clipboard"), err
}

func logDir() (string, error) {
	if state := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(state) {
		return filepath.Join(state, "seamless-clipboard"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "seamless-clipboard"), err
}

func autostartPath() (string, error) {
	base, err := os.UserConfigDir()
	return filepath.Join(base, "autostart", "seamless-clipboard.desktop"), err
}

func setAutostart(program string, args []string) error {
	path, err := autostartPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(desktopEntry(program, args)), 0o644)
}

func desktopEntry(program string, args []string) string {
	// A desktop file has two levels of escapes: for the quoted argument, and
	// for the value.
	quote := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`)
	line := ""
	for _, a := range append([]string{program}, args...) {
		line += ` "` + quote.Replace(a) + `"`
	}
	return "[Desktop Entry]\nType=Application\nName=Seamless Clipboard\n" +
		"Comment=Share the clipboard with other computers\nExec=" + line[1:] + "\nNoDisplay=true\n"
}

func removeAutostart() error {
	path, err := autostartPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// startDetached starts a program that goes on after this terminal closes.
func startDetached(program string, args []string) error {
	cmd := exec.Command(program, args...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func removeProgram(path string) error { return os.Remove(path) }

func tryLock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == syscall.EWOULDBLOCK {
		return errLocked
	}
	return err
}
