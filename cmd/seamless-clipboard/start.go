package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/keeper"
	"github.com/jenga201/SeamlessClipboard/internal/update"
)

// These can be set at build time, for a fork or a test.
var (
	version   = "dev"
	updateURL = "https://github.com/jenga201/SeamlessClipboard/releases"
	updateKey = "AD7SOtEl1Zk/XfXV9ec9734madwxDKQYQgCal1GVgQM=" // the public half of the signing key
)

const (
	system = runtime.GOOS + "-" + runtime.GOARCH

	maxLog      = 1 << 20
	stopTimeout = 40 * time.Second // longer than a node needs to stop
)

// start keeps the program running until the user logs out. A second start
// replaces the first one: the newest login has the right desktop.
func start(dir string) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	if program, err = filepath.EvalSymlinks(program); err != nil {
		return err
	}
	logs, err := logDir()
	if err != nil {
		return err
	}
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.MkdirAll(logs, 0o700)); err != nil {
		return err
	}
	out := &keeper.LogFile{Path: filepath.Join(logs, "log.txt"), Max: maxLog}
	log := slog.New(slog.NewTextHandler(out, nil))
	if err := stopOther(dir); err != nil {
		return err
	}
	unlock, err := lock(startLock(dir), 5*time.Second)
	if err != nil {
		return err
	}
	defer unlock()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Info("started", "version", version)
	k := &keeper.Keeper{
		Program:     program,
		Args:        []string{"-dir", dir, "-supervised", "run"},
		Config:      configPath(dir),
		Version:     version,
		System:      system,
		Bad:         filepath.Join(dir, "bad-version"),
		Updates:     func() bool { return false },
		Errors:      out,
		Log:         log,
		Healthy:     time.Minute,
		FirstCheck:  10 * time.Second,
		CheckEvery:  24 * time.Hour,
		RetryUpdate: 10 * time.Minute, // the network can come up after the login
		MaxWait:     5 * time.Minute,
		StopWait:    stopTimeout,
	}
	if key, err := update.ParseKey(updateKey); err != nil {
		log.Warn("this build cannot update itself", "error", err)
	} else {
		k.Source = update.Source{URL: updateURL, Key: key}
		k.Updates = func() bool { return autoUpdate(configPath(dir)) }
	}
	k.Run(ctx)
	return nil
}

// autoUpdate reads the setting. It is on if the file does not say so, and off
// if nobody can tell. The rest of the config can still be incomplete.
func autoUpdate(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var c struct {
		AutoUpdate *bool `json:"auto_update"`
	}
	if json.Unmarshal(data, &c) != nil {
		return false
	}
	return c.AutoUpdate == nil || *c.AutoUpdate
}

func startLock(dir string) string { return filepath.Join(dir, "start.lock") }
func runLock(dir string) string   { return filepath.Join(dir, "run.lock") }

var errLocked = errors.New("locked")

// lock makes this process the only one with the file, and writes its number in
// it. The system unlocks the file when the process ends.
func lock(path string, wait time.Duration) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if err = tryLock(f); err != errLocked || time.Now().After(deadline) {
			break
		}
	}
	if err == nil {
		if err = f.Truncate(0); err == nil {
			_, err = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return func() { f.Close() }, nil
}

// stopOther ends a running start for the same folder. The program that it
// keeps running then ends by itself.
func stopOther(dir string) error {
	path := startLock(dir)
	for range 50 {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		err = tryLock(f)
		if err != errLocked {
			f.Close()
			return err
		}
		// The process still has the lock, so the number is its own.
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return err
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
				p.Release()
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the running program does not stop")
}
