package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// install puts this program in the folder for programs of the user, starts it
// at each login, and starts it now. It also replaces an older installation.
func install(dir string) error {
	target, err := installPath()
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if err := initialize(dir); err != nil {
		return err
	}
	if err := stopOther(dir); err != nil {
		return err
	}
	// A program that was started by hand does not end by itself.
	unlock, err := lock(runLock(dir), stopTimeout)
	if err != nil {
		return fmt.Errorf("seamless-clipboard still runs, stop it first: %w", err)
	}
	unlock()
	if err := copySelf(target); err != nil {
		return err
	}
	args := []string{"start"}
	if dir != defaultDir() {
		args = []string{"-dir", dir, "start"}
	}
	if err := setAutostart(target, args); err != nil {
		return err
	}
	if err := startDetached(target, args); err != nil {
		return err
	}
	logs, _ := logDir()
	fmt.Println("program     ", target)
	fmt.Println("log         ", filepath.Join(logs, "log.txt"))
	fmt.Println("version     ", version)
	if c, err := loadConfig(configPath(dir)); err != nil {
		fmt.Println("\nThe program waits for a complete config file:", err)
	} else {
		fmt.Println("\nInstalled and started. Other computers in the config:", len(c.Peers))
	}
	return nil
}

// copySelf writes this program to target. A running program there cannot be
// overwritten, but it can be renamed.
func copySelf(target string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	a, err := os.Stat(self)
	if err != nil {
		return err
	}
	if b, err := os.Stat(target); err == nil && os.SameFile(a, b) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	// The next start removes the old file.
	old := fmt.Sprintf("%s.old-%d", target, time.Now().Unix())
	if err := os.Rename(target, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(target+".new", target); err != nil {
		return err
	}
	os.Remove(old)
	return nil
}

// uninstall keeps the key and the config.
func uninstall(dir string) error {
	target, err := installPath()
	if err != nil {
		return err
	}
	if err := removeAutostart(); err != nil {
		return err
	}
	if err := stopOther(dir); err != nil {
		return err
	}
	if unlock, err := lock(runLock(dir), stopTimeout); err == nil {
		unlock()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("seamless-clipboard still runs, stop it first: %w", err)
	}
	files, _ := filepath.Glob(target + ".*")
	logs, err := logDir()
	if err != nil {
		return err
	}
	files = append(files, filepath.Join(logs, "log.txt"), filepath.Join(logs, "log.txt.old"))
	for _, f := range files {
		os.Remove(f)
	}
	if err := removeProgram(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Println("Removed. The key and the config are still in", dir)
	return nil
}
