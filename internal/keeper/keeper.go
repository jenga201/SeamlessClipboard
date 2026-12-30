// Package keeper keeps the program running: it starts it, starts it again
// after a crash or a config change, and changes it to a new version.
//
// The program gets one line on its input, and ends when the input closes. What
// it writes to its output at the end is that line for the next start.
package keeper

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/update"
)

// Keeper keeps one program running.
type Keeper struct {
	Program string   // path of the program file
	Args    []string // arguments to run it
	Config  string   // the program starts again when this file changes
	Version string   // version of the program file
	System  string   // system in the update manifest
	Bad     string   // file that remembers a version that failed
	Source  update.Source
	Updates func() bool // are updates on
	Errors  io.Writer   // error output of the program
	Log     *slog.Logger

	// Times, shorter in tests.
	Healthy     time.Duration // a program that runs this long works
	FirstCheck  time.Duration // after the start
	CheckEvery  time.Duration
	RetryUpdate time.Duration // after a failed check
	MaxWait     time.Duration // longest wait before a new start
	StopWait    time.Duration // for the program to end

	state []byte // for the next start
}

// wallClock gives a time that also runs while the computer sleeps. Tests
// change it.
var wallClock = func() time.Time { return time.Now().Round(0) }

var closed = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// child is a running program.
type child struct {
	cmd     *exec.Cmd
	stdin   io.Closer
	stdout  bytes.Buffer
	started time.Time
	done    chan struct{}
}

// Run works until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	k.clean()
	var (
		c       *child
		wait    time.Duration
		trial   string // path of the old version, while the new one must prove itself
		trialOf string // version from before the change
		config  = k.configTime()
		restart = time.NewTimer(0)
		check   = wallClock().Add(k.FirstCheck)
		poll    = time.NewTicker(min(2*time.Second, k.Healthy/4))
	)
	defer poll.Stop()
	defer func() { k.stop(c) }()

	goBack := func() {
		k.Log.Error("the new version failed, going back", "version", k.Version, "to", trialOf)
		os.WriteFile(k.Bad, []byte(k.Version), 0o600)
		if err := replace(trial, k.Program, k.Program+".failed"); err != nil {
			k.Log.Error("cannot go back", "error", err)
		}
		os.Remove(k.Program + ".failed")
		k.Version, trial = trialOf, ""
	}

	for {
		// Timers stop while a computer sleeps, but the clock does not.
		var due <-chan struct{}
		if now := wallClock(); !now.Before(check) || check.Sub(now) > k.CheckEvery {
			due = closed
		}
		var done chan struct{}
		if c != nil {
			done = c.done
		}
		select {
		case <-ctx.Done():
			return

		case <-restart.C:
			if c != nil {
				continue
			}
			var err error
			if c, err = k.start(); err != nil {
				k.Log.Error("cannot start the program", "error", err)
				if trial != "" {
					goBack()
				}
				wait = min(max(2*wait, time.Second), k.MaxWait)
				restart.Reset(wait)
			}

		case <-done:
			ran := time.Since(c.started)
			k.stop(c)
			c = nil
			if trial != "" {
				goBack()
				wait = 0
			} else if ran > k.Healthy {
				wait = time.Second
			} else {
				wait = min(max(2*wait, time.Second), k.MaxWait)
			}
			k.Log.Warn("the program ended, starting it again", "after", ran.Round(time.Second), "wait", wait)
			restart.Reset(wait)

		case <-poll.C:
			if t := k.configTime(); !t.Equal(config) {
				config = t
				k.Log.Info("the config changed, starting again")
				k.stop(c)
				c, wait = nil, 0
				restart.Reset(0)
				continue
			}
			if trial != "" && c != nil && time.Since(c.started) > k.Healthy {
				k.Log.Info("the new version works", "version", k.Version)
				trial = ""
				k.clean()
			}

		case <-due:
			check = wallClock().Add(k.CheckEvery)
			if trial != "" || !k.Updates() {
				continue
			}
			version, file, err := k.fetch(ctx)
			if err != nil {
				k.Log.Warn("cannot update", "error", err)
				check = wallClock().Add(k.RetryUpdate)
				continue
			}
			if file == "" {
				continue
			}
			// A program that already failed cannot show that the new version
			// is worse.
			works := c != nil && (wait == 0 || time.Since(c.started) > k.Healthy)
			k.stop(c)
			c, wait = nil, 0
			old := k.Program + ".old-" + k.Version
			if err := replace(file, k.Program, old); err != nil {
				k.Log.Error("cannot update", "error", err)
			} else {
				k.Log.Info("updated", "from", k.Version, "to", version)
				if works {
					trial, trialOf = old, k.Version
				} else {
					os.Remove(old)
				}
				k.Version = version
			}
			restart.Reset(0)
		}
	}
}

// fetch downloads a newer version next to the program. The file is "" if there
// is no newer one.
func (k *Keeper) fetch(ctx context.Context) (version, file string, err error) {
	m, err := k.Source.Latest(ctx)
	if err != nil {
		return "", "", err
	}
	if !update.Newer(m.Version, k.Version) {
		return "", "", nil
	}
	if bad, _ := os.ReadFile(k.Bad); strings.TrimSpace(string(bad)) == m.Version {
		return "", "", nil
	}
	file = k.Program + ".new"
	return m.Version, file, k.Source.Download(ctx, m, k.System, file)
}

func (k *Keeper) start() (*child, error) {
	cmd := exec.Command(k.Program, k.Args...)
	c := &child{cmd: cmd, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &c.stdout, k.Errors
	hide(cmd)
	// The input also closes if this process is killed.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c.stdin, c.started = stdin, time.Now()
	state := append(k.state, '\n')
	k.state = nil
	go stdin.Write(state)
	go func() {
		cmd.Wait()
		close(c.done)
	}()
	return c, nil
}

func (k *Keeper) stop(c *child) {
	if c == nil {
		return
	}
	c.stdin.Close()
	select {
	case <-c.done:
	case <-time.After(k.StopWait):
		c.cmd.Process.Kill()
		<-c.done
	}
	k.state = bytes.TrimSpace(c.stdout.Bytes())
}

func (k *Keeper) configTime() time.Time {
	info, err := os.Stat(k.Config)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// clean removes old versions. On Windows, a version that still runs cannot be
// removed; the next start does it.
func (k *Keeper) clean() {
	old, _ := filepath.Glob(k.Program + ".old-*")
	for _, path := range append(old, k.Program+".new", k.Program+".failed") {
		os.Remove(path)
	}
}

// replace puts file in the place of program, and keeps the program as old.
// This works while the program runs, also on Windows.
func replace(file, program, old string) error {
	os.Remove(old)
	if err := os.Rename(program, old); err != nil {
		return err
	}
	if err := os.Rename(file, program); err != nil {
		os.Rename(old, program)
		return err
	}
	return nil
}
