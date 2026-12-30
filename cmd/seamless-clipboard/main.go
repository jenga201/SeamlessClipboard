// Command seamless-clipboard shares the clipboard with other computers on the
// local network.
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
	"github.com/jenga201/SeamlessClipboard/internal/link"
	"github.com/jenga201/SeamlessClipboard/internal/node"
)

const usage = `Usage: seamless-clipboard [flags] <command>

  install     install for this user, start now and at each login
  uninstall   remove the program, but keep the key and the config file
  init        make a key and a config file, and print the fingerprint
  run         share the clipboard until Ctrl+C
  start       share the clipboard in the background, and update (login does this)
  version     print the version

Flags:
`

const defaultInline = 1 << 20

type config struct {
	Listen      string `json:"listen"`
	InlineLimit *int   `json:"inline_limit"`
	AutoUpdate  *bool  `json:"auto_update,omitempty"` // read by autoUpdate
	Peers       []peer `json:"peers"`
}

type peer struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
}

func defaultDir() string {
	base, _ := os.UserConfigDir()
	return filepath.Join(base, "seamless-clipboard")
}

func main() {
	attachConsole()
	dir := flag.String("dir", defaultDir(), "folder with the key and the config file")
	supervised := flag.Bool("supervised", false, "for start: end when the input closes")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	var err error
	switch flag.Arg(0) {
	case "install":
		err = install(*dir)
	case "uninstall":
		err = uninstall(*dir)
	case "init":
		err = initialize(*dir)
	case "run":
		err = run(*dir, *supervised)
	case "start":
		err = start(*dir)
	case "version":
		fmt.Println(version)
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "seamless-clipboard:", err)
		os.Exit(1)
	}
}

func keyPath(dir string) string    { return filepath.Join(dir, "key.pem") }
func configPath(dir string) string { return filepath.Join(dir, "config.json") }

// initialize keeps files that exist already.
func initialize(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := link.NewKey(keyPath(dir)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	id, err := link.LoadIdentity(keyPath(dir))
	if err != nil {
		return err
	}
	limit := defaultInline
	data, err := json.MarshalIndent(config{InlineLimit: &limit, Peers: []peer{}}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(configPath(dir), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write(append(data, '\n'))
		err = errors.Join(err, f.Close())
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fmt.Println("config      ", configPath(dir))
	fmt.Println("fingerprint ", id.Fingerprint)
	return nil
}

func loadConfig(path string) (*config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	limit := defaultInline
	c := &config{InlineLimit: &limit}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.InlineLimit == nil || *c.InlineLimit < 0 || *c.InlineLimit > link.MaxBody {
		return nil, fmt.Errorf("%s: inline_limit must be 0 to %d", path, link.MaxBody)
	}
	if len(c.Peers) == 0 {
		return nil, fmt.Errorf("%s: no peers", path)
	}
	for i := range c.Peers {
		p := &c.Peers[i]
		p.Fingerprint = strings.ToLower(p.Fingerprint)
		if b, err := hex.DecodeString(p.Fingerprint); err != nil || len(b) != 32 {
			return nil, fmt.Errorf("%s: peer %q: the fingerprint must be 64 hexadecimal digits", path, p.Name)
		}
		if p.Address == "" && c.Listen == "" {
			return nil, fmt.Errorf("%s: peer %q: needs an address, because this computer does not listen", path, p.Name)
		}
	}
	return c, nil
}

// run shares the clipboard. If supervised, its input and output are for the
// keeper package.
func run(dir string, supervised bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second Ctrl+C ends at once
	var state *node.State
	if supervised {
		in := bufio.NewReader(os.Stdin)
		line, err := in.ReadBytes('\n')
		if err != nil {
			return nil // it must end already
		}
		json.Unmarshal(line, &state) // no state is fine
		go func() {
			io.Copy(io.Discard, in)
			stop()
		}()
	}

	id, err := link.LoadIdentity(keyPath(dir))
	if err != nil {
		return fmt.Errorf("%w (run \"seamless-clipboard init\" first)", err)
	}
	c, err := loadConfig(configPath(dir))
	if err != nil {
		return err
	}
	// The one before can still finish a transfer.
	unlock, err := lock(runLock(dir), stopTimeout)
	if err != nil {
		return fmt.Errorf("seamless-clipboard runs already: %w", err)
	}
	defer unlock()
	board, err := clip.Open("auto")
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("clipboard ready", "version", version, "backend", board.Name())

	n := node.New(id.Fingerprint, *c.InlineLimit, board, log)
	if state != nil {
		n.Resume(state)
	}
	var peers []link.Peer
	for _, p := range c.Peers {
		peers = append(peers, link.Peer(p))
	}
	l, err := link.New(id, c.Listen, peers, n.Handler(), log)
	if err != nil {
		return fmt.Errorf("%s: %w", configPath(dir), err)
	}
	linkCtx, stopLink := context.WithCancel(context.Background())
	defer stopLink()
	go l.Run(linkCtx)
	if err := n.Run(ctx); err != nil {
		return err
	}
	if s := n.State(); supervised && s != nil {
		return json.NewEncoder(os.Stdout).Encode(s)
	}
	return nil
}
