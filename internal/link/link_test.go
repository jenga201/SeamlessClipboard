package link

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func identity(t *testing.T) *Identity {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := NewKey(path); err != nil {
		t.Fatal(err)
	}
	if err := NewKey(path); err == nil {
		t.Error("NewKey replaced a key")
	}
	id, err := LoadIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// listener starts a link that trusts peer, and returns its address.
func listener(t *testing.T, id, peer *Identity, h Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	l, err := New(id, addr, []Peer{{Name: "peer", Fingerprint: peer.Fingerprint}}, h, discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go l.Run(ctx)
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return addr
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the link does not listen")
	return ""
}

func TestRefusesUnknownComputer(t *testing.T) {
	server, trusted, stranger := identity(t), identity(t), identity(t)
	up := make(chan string, 1)
	addr := listener(t, server, trusted, Handler{
		Up:      func(c *Conn) { up <- c.Peer.Fingerprint; c.Send(Message{Type: "secret"}) },
		Message: func(*Conn, Message) {},
		Down:    func(*Conn) {},
	})
	anyone := func(string) bool { return true }

	for name, config := range map[string]*tls.Config{
		"stranger":       stranger.tlsConfig(anyone),
		"no certificate": {InsecureSkipVerify: true},
		"old TLS":        {InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12},
	} {
		c, err := tls.Dial("tcp", addr, config)
		if err != nil {
			continue
		}
		// In TLS 1.3 the client learns only with the first read that the
		// server refused it.
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if n, err := c.Read(make([]byte, 1)); n > 0 || err == nil {
			t.Errorf("%s: got data", name)
		} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Errorf("%s: the connection stayed open", name)
		}
		c.Close()
	}
	select {
	case fp := <-up:
		t.Fatalf("connected to %s", fp)
	default:
	}

	c, err := tls.Dial("tcp", addr, trusted.tlsConfig(anyone))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if m, err := readMessage(c); err != nil || m.Type != "secret" {
		t.Errorf("the trusted computer got %+v, %v", m, err)
	}
}

func TestDialRefusesWrongComputer(t *testing.T) {
	us, expected, other := identity(t), identity(t), identity(t)
	// Another computer answers at the address of the peer.
	addr := listener(t, other, us, Handler{Up: func(*Conn) {}, Message: func(*Conn, Message) {}, Down: func(*Conn) {}})
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	c := tls.Client(raw, us.tlsConfig(func(fp string) bool { return fp == expected.Fingerprint }))
	if err := c.Handshake(); err == nil || !strings.Contains(err.Error(), "unknown computer") {
		t.Errorf("got %v", err)
	}
}

func TestListenAddress(t *testing.T) {
	id := identity(t)
	for addr, ok := range map[string]bool{
		"192.168.1.2:7719": true, "[fd00::1]:7719": true, "": true,
		"0.0.0.0:7719": false, "[::]:7719": false, ":7719": false, "8.8.8.8:7719": false,
	} {
		if _, err := New(id, addr, nil, Handler{}, discard); (err == nil) != ok {
			t.Errorf("%q: %v", addr, err)
		}
	}
}

func TestMessage(t *testing.T) {
	var b bytes.Buffer
	want := Message{Type: "x", ID: 7, Origin: "o", Time: 1 << 62, Size: 3, Body: []byte("abc")}
	if err := writeMessage(&b, want); err != nil {
		t.Fatal(err)
	}
	got, err := readMessage(&b)
	if err != nil || got.Time != want.Time || string(got.Body) != "abc" || got.ID != 7 {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := readMessage(strings.NewReader("\xff\xff\xff\xff\xff\xff\xff\xff")); err == nil {
		t.Error("a huge message was accepted")
	}
}
