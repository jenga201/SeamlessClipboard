// Package link keeps one encrypted connection to each trusted computer on the
// local network, and connects again when it breaks.
package link

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

const (
	dialTimeout    = 5 * time.Second
	retryInterval  = 3 * time.Second
	listenInterval = 5 * time.Second
)

// Peer is a trusted computer.
type Peer struct {
	Name        string
	Address     string // host:port; empty if only the peer can connect
	Fingerprint string
}

// Handler gets the events of all connections. Its functions must not block.
type Handler struct {
	Up      func(*Conn)
	Message func(*Conn, Message)
	Down    func(*Conn)
}

// Link connects this computer to its peers.
type Link struct {
	id      *Identity
	listen  string
	peers   map[string]Peer // by fingerprint
	tls     *tls.Config
	handler Handler
	log     *slog.Logger

	mu    sync.Mutex // also keeps Up and Down in order
	conns map[string]*Conn
}

// New prepares the connections. An empty listen address means that this
// computer only connects to others.
func New(id *Identity, listen string, peers []Peer, h Handler, log *slog.Logger) (*Link, error) {
	l := &Link{id: id, listen: listen, peers: map[string]Peer{}, handler: h, log: log, conns: map[string]*Conn{}}
	if listen != "" {
		// One fixed address, so that the program is not open on a VPN or
		// another network by accident.
		addr, err := netip.ParseAddrPort(listen)
		if err != nil {
			return nil, fmt.Errorf("listen address: %w", err)
		}
		if !isLAN(addr.Addr()) {
			return nil, fmt.Errorf("listen address %s is not one address on the local network", listen)
		}
	}
	for _, p := range peers {
		if p.Fingerprint == id.Fingerprint {
			return nil, fmt.Errorf("peer %q has the fingerprint of this computer", p.Name)
		}
		if _, ok := l.peers[p.Fingerprint]; ok {
			return nil, fmt.Errorf("peer %q has the same fingerprint as another peer", p.Name)
		}
		l.peers[p.Fingerprint] = p
	}
	l.tls = id.tlsConfig(func(fp string) bool { _, ok := l.peers[fp]; return ok })
	return l, nil
}

// Run connects until ctx ends.
func (l *Link) Run(ctx context.Context) {
	var wg sync.WaitGroup
	if l.listen != "" {
		wg.Go(func() { l.accept(ctx) })
	}
	for _, p := range l.peers {
		if p.Address != "" {
			wg.Go(func() { l.dial(ctx, p) })
		}
	}
	wg.Go(func() { l.watchSleep(ctx) })
	<-ctx.Done()
	l.closeAll(ctx.Err())
	wg.Wait()
}

func (l *Link) closeAll(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		go c.close(err)
	}
}

// watchSleep drops all connections after this computer slept, instead of
// waiting until they time out. The clock runs on during sleep, but the timer
// does not.
func (l *Link) watchSleep(ctx context.Context) {
	const interval = 2 * time.Second
	tick := time.NewTicker(interval)
	defer tick.Stop()
	last := time.Now().Round(0) // Round removes the timer reading
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := time.Now().Round(0)
		if now.Sub(last) > interval+5*time.Second {
			l.log.Info("this computer slept, connecting again")
			l.closeAll(errors.New("this computer slept"))
		}
		last = now
	}
}

func (l *Link) accept(ctx context.Context) {
	for ctx.Err() == nil {
		// The address can be missing for a while, for example at startup.
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", l.listen)
		if err != nil {
			l.log.Warn("cannot listen, trying again", "address", l.listen, "error", err)
			sleep(ctx, listenInterval)
			continue
		}
		l.log.Info("listening", "address", ln.Addr().String())
		stop := context.AfterFunc(ctx, func() { ln.Close() })
		for {
			raw, err := ln.Accept()
			if err != nil {
				if ctx.Err() == nil {
					l.log.Warn("listening stopped, trying again", "error", err)
					sleep(ctx, listenInterval)
				}
				break
			}
			go l.incoming(ctx, raw)
		}
		stop()
		ln.Close()
	}
}

func (l *Link) incoming(ctx context.Context, raw net.Conn) {
	from := raw.RemoteAddr().String()
	if addr, err := netip.ParseAddrPort(from); err != nil || !isLAN(addr.Addr()) {
		l.log.Warn("refused a connection from outside the local network", "from", from)
		raw.Close()
		return
	}
	if err := l.connect(ctx, tls.Server(timedConn{raw}, l.tls), false); err != nil {
		l.log.Warn("refused a connection", "from", from, "error", err)
	}
}

func (l *Link) dial(ctx context.Context, p Peer) {
	// This computer must not talk to a wrong peer at this address.
	config := l.id.tlsConfig(func(fp string) bool { return fp == p.Fingerprint })
	dialer := net.Dialer{Timeout: dialTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		if addr, err := netip.ParseAddrPort(address); err != nil || !isLAN(addr.Addr()) {
			return fmt.Errorf("%s is not on the local network", address)
		}
		return nil
	}}
	lastError := ""
	for ctx.Err() == nil {
		if l.connected(p.Fingerprint) {
			sleep(ctx, retryInterval)
			continue
		}
		raw, err := dialer.DialContext(ctx, "tcp", p.Address)
		if err == nil {
			err = l.connect(ctx, tls.Client(timedConn{raw}, config), true)
		}
		// Log each problem once, not every few seconds.
		if err != nil && ctx.Err() == nil && err.Error() != lastError {
			l.log.Info("cannot connect, trying again", "peer", p.Name, "error", err)
		}
		lastError = ""
		if err != nil {
			lastError = err.Error()
		}
		sleep(ctx, retryInterval)
	}
}

func (l *Link) connected(fingerprint string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conns[fingerprint] != nil
}

// connect checks the other computer and then uses the connection until it
// ends. It returns an error only if the check failed.
func (l *Link) connect(ctx context.Context, conn *tls.Conn, dialed bool) error {
	defer conn.Close()
	hctx, cancel := context.WithTimeout(ctx, dialTimeout)
	err := conn.HandshakeContext(hctx)
	cancel()
	if err != nil {
		return err
	}
	peer := l.peers[fingerprint(conn.ConnectionState().PeerCertificates[0])]
	c := newConn(conn, peer, dialed)
	if !l.add(c) {
		return nil
	}
	go c.write()
	c.read(func(m Message) { l.handler.Message(c, m) })
	l.remove(c)
	return nil
}

// add makes c the connection to its peer. When both computers connect at the
// same time, both keep the connection that the lower fingerprint started.
func (l *Link) add(c *Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	fp := c.Peer.Fingerprint
	if old := l.conns[fp]; old != nil {
		preferred := l.id.Fingerprint < fp
		if c.dialed != old.dialed && c.dialed != preferred {
			return false
		}
		// The new connection is better, or the old one is broken.
		old.close(errors.New("replaced by a new connection"))
		l.handler.Down(old)
	}
	l.conns[fp] = c
	l.log.Info("connected", "peer", c.Peer.Name)
	l.handler.Up(c)
	return true
}

func (l *Link) remove(c *Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns[c.Peer.Fingerprint] == c {
		delete(l.conns, c.Peer.Fingerprint)
		l.log.Info("disconnected", "peer", c.Peer.Name, "reason", c.err)
		l.handler.Down(c)
	}
}

// isLAN tells if a is one address on a private network.
func isLAN(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
