package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "SeamlessClipboard"
)

// attachConsole shows the output in the terminal that started the program. The
// program is not a console program, because then Windows would open a window at
// each login.
func attachConsole() {
	if h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && h != 0 && h != windows.InvalidHandle {
		return // the output goes to a file or a pipe
	}
	const parent = ^uintptr(0) // ATTACH_PARENT_PROCESS
	attach := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")
	if ok, _, _ := attach.Call(parent); ok == 0 {
		return
	}
	if out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
		os.Stdout, os.Stderr = out, out
	}
}

func installDir() (string, error) {
	base, err := os.UserCacheDir() // %LocalAppData%
	return filepath.Join(base, "SeamlessClipboard"), err
}

func installPath() (string, error) {
	dir, err := installDir()
	return filepath.Join(dir, "seamless-clipboard.exe"), err
}

func logDir() (string, error) { return installDir() }

func commandLine(program string, args []string) string {
	line := []string{`"` + program + `"`}
	for _, a := range args {
		line = append(line, windows.EscapeArg(a))
	}
	return strings.Join(line, " ")
}

func setAutostart(program string, args []string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(runName, commandLine(program, args))
}

func removeAutostart() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if err := key.DeleteValue(runName); !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// startDetached starts a program that goes on after this terminal closes.
func startDetached(program string, args []string) error {
	cmd := exec.Command(program, args...)
	cmd.Dir = filepath.Dir(program)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// removeProgram removes the program and its folder if that is empty. Windows
// cannot remove a running program, so for this program a shell does it later.
func removeProgram(path string) error {
	dir := filepath.Dir(path)
	if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
		os.Remove(dir)
		return err
	}
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	cmd := exec.Command(shell)
	cmd.Dir = filepath.Dir(dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine:       `cmd.exe /d /c "ping -n 3 127.0.0.1 >nul & del "` + path + `" & rmdir "` + dir + `""`,
	}
	return cmd.Start()
}

// tryLock locks a byte far after the end, so that others can read the file.
func tryLock(f *os.File) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{OffsetHigh: 1})
	if err == windows.ERROR_LOCK_VIOLATION {
		return errLocked
	}
	return err
}
