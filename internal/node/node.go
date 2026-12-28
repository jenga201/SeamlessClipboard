// Package node decides which computer has the live clipboard content, and
// moves that content.
//
// A copy goes to all other computers as an announcement. Short text is inside
// the announcement. Longer text stays on the computer where it was copied,
// until an application on another computer asks for it.
package node

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
	"github.com/jenga201/SeamlessClipboard/internal/link"
)

// Message types.
const (
	msgHello    = "hello"    // Origin and Time of the live content the sender knows
	msgAnnounce = "announce" // new live content; Body has the text if it is short
	msgFetch    = "fetch"    // asks for the text of Origin and Time
	msgData     = "data"     // a part of the text for fetch ID
	msgEnd      = "end"      // the end of the text for fetch ID, or an Error
)

const (
	chunkSize    = 64 << 10
	stallTimeout = 5 * time.Second // a fetch without data for this long fails
	offerRetries = 5
)

var (
	errOffline  = errors.New("the computer with the content is not connected")
	errStalled  = errors.New("the computer with the content does not answer")
	errReplaced = errors.New("something else was copied")
	errStopped  = errors.New("the program is stopping")
)

// item is one copy. Items are not changed, except for the fields that say so.
type item struct {
	origin  string // fingerprint of the computer where it was copied
	time    int64  // when, in nanoseconds
	size    int
	cleared bool // the clipboard was cleared

	text  string // changes once, when it is fetched
	have  bool   // text is here
	fetch *fetch // running fetch
}

// newer tells if a replaces b. All computers must come to the same answer.
func (a *item) newer(b *item) bool {
	if b == nil {
		return true
	}
	if a.time != b.time {
		return a.time > b.time
	}
	return a.origin < b.origin
}

type fetch struct {
	id      uint64
	data    []byte
	last    time.Time // when data came
	waiting []chan<- result
}

type result struct {
	text string
	err  error
}

// Node is the clipboard of this computer in the group. All fields are used by
// the event loop only.
type Node struct {
	self   string // fingerprint of this computer
	inline int
	log    *slog.Logger
	board  clip.Clipboard
	events chan func()
	done   chan struct{}
	jobs   chan job

	live      *item
	fetches   map[uint64]*item // running fetches; an item can be replaced already
	offered   bool             // the live content was put on the clipboard by us
	onBoard   bool             // the live content is on the clipboard of this computer
	withdrawn bool             // the live content was taken off, because it cannot be fetched
	conns     map[string]*link.Conn
	lastFetch uint64
}

// New makes a node. Text up to inline bytes goes along with the announcement.
func New(self string, inline int, board clip.Clipboard, log *slog.Logger) *Node {
	return &Node{
		self: self, inline: inline, board: board, log: log,
		events:  make(chan func(), 64),
		done:    make(chan struct{}),
		jobs:    make(chan job, 1),
		conns:   map[string]*link.Conn{},
		fetches: map[uint64]*item{},
	}
}

// Handler connects the node to a link.
func (n *Node) Handler() link.Handler {
	return link.Handler{
		Up:      func(c *link.Conn) { n.do(func() { n.up(c) }) },
		Down:    func(c *link.Conn) { n.do(func() { n.down(c) }) },
		Message: func(c *link.Conn, m link.Message) { n.do(func() { n.message(c, m) }) },
	}
}

func (n *Node) do(f func()) error {
	select {
	case n.events <- f:
		return nil
	case <-n.done:
		return errStopped
	}
}

// Run works until ctx ends or the clipboard is lost.
func (n *Node) Run(ctx context.Context) error {
	defer close(n.done)
	go n.work()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case c, ok := <-n.board.Changes():
			if !ok {
				return n.board.Err()
			}
			n.changed(c)
		case f := <-n.events:
			f()
		case now := <-tick.C:
			for _, it := range n.fetches {
				if now.Sub(it.fetch.last) > stallTimeout {
					n.endFetch(it, errStalled)
				}
			}
		}
	}
}

// changed handles a change of the clipboard on this computer.
func (n *Node) changed(c clip.Change) {
	it := &item{origin: n.self, size: len(c.Text), text: c.Text, have: true}
	switch {
	case c.Own:
		// Our offer can come just after a local copy and hide it. The local
		// copy is newer, so put it back.
		if n.live != nil && n.live.origin == n.self && !n.live.cleared && !n.offered {
			n.offer()
		}
		return
	case c.Err != nil:
		n.log.Warn("cannot read the copied text", "error", c.Err)
		n.onBoard, n.withdrawn = false, false
		return
	case c.Cleared || c.HasText && c.Text == "":
		// Password managers do this. Clear only what we shared.
		if n.live == nil || !n.onBoard || n.live.cleared {
			return
		}
		it.cleared = true
	case !c.HasText: // an image, files, or the application closed
		n.onBoard, n.withdrawn = false, false
		return
	case n.live != nil && n.live.have && !n.live.cleared && n.live.text == c.Text:
		// The same text again, for example from a clipboard history tool.
		n.onBoard, n.withdrawn = true, false
		return
	}
	it.time = time.Now().UnixNano()
	if n.live != nil && it.time <= n.live.time {
		it.time = n.live.time + 1
	}
	n.setLive(it)
	n.onBoard = !it.cleared
	n.log.Info("copied here", "bytes", it.size, "cleared", it.cleared)
	for _, conn := range n.conns {
		conn.Send(n.announcement())
	}
}

func (n *Node) setLive(it *item) {
	n.live = it
	n.offered, n.withdrawn = false, false
}

func (n *Node) announcement() link.Message {
	it := n.live
	m := link.Message{Type: msgAnnounce, Origin: it.origin, Time: it.time, Size: it.size, Cleared: it.cleared}
	if it.have && it.size <= n.inline {
		m.Body = []byte(it.text)
	}
	return m
}

func (n *Node) up(c *link.Conn) {
	n.conns[c.Peer.Fingerprint] = c
	hello := link.Message{Type: msgHello}
	if n.live != nil {
		hello.Origin, hello.Time = n.live.origin, n.live.time
		if n.withdrawn && n.live.origin == c.Peer.Fingerprint {
			n.offer() // it can be fetched again
		}
	}
	c.Send(hello)
}

func (n *Node) down(c *link.Conn) {
	fp := c.Peer.Fingerprint
	if n.conns[fp] != c {
		return
	}
	delete(n.conns, fp)
	for _, it := range n.fetches {
		if it.origin == fp {
			n.endFetch(it, errOffline)
		}
	}
}

func (n *Node) message(c *link.Conn, m link.Message) {
	switch m.Type {
	case msgHello:
		if n.live != nil && n.live.newer(&item{origin: m.Origin, time: m.Time}) {
			c.Send(n.announcement())
		}
	case msgAnnounce:
		n.announced(c, m)
	case msgFetch:
		it := n.live
		if it == nil || !it.have || it.origin != m.Origin || it.time != m.Time {
			c.Send(link.Message{Type: msgEnd, ID: m.ID, Error: errReplaced.Error()})
			return
		}
		n.log.Info("sending the text", "to", c.Peer.Name, "bytes", it.size)
		go send(c, m.ID, it.text)
	case msgData, msgEnd:
		it := n.fetches[m.ID]
		if it == nil {
			return // it failed already
		}
		it.fetch.data = append(it.fetch.data, m.Body...)
		it.fetch.last = time.Now()
		switch {
		case len(it.fetch.data) > it.size:
			n.endFetch(it, errors.New("the text has the wrong size"))
		case m.Type == msgData:
		case m.Error != "":
			n.endFetch(it, errors.New(m.Error))
		case len(it.fetch.data) != it.size:
			n.endFetch(it, errors.New("the text has the wrong size"))
		default:
			it.text, it.have = string(it.fetch.data), true
			n.endFetch(it, nil)
		}
	}
}

func send(c *link.Conn, id uint64, text string) {
	for len(text) > 0 {
		part := text[:min(len(text), chunkSize)]
		if c.SendBulk(link.Message{Type: msgData, ID: id, Body: []byte(part)}) != nil {
			return
		}
		text = text[len(part):]
	}
	c.SendBulk(link.Message{Type: msgEnd, ID: id})
}

// announced handles a copy on another computer.
func (n *Node) announced(c *link.Conn, m link.Message) {
	it := &item{origin: m.Origin, time: m.Time, size: m.Size, cleared: m.Cleared}
	if len(m.Body) == m.Size {
		it.text, it.have = string(m.Body), true
	}
	if m.Size < 0 || !it.newer(n.live) {
		return
	}
	wasOnBoard := n.onBoard
	n.setLive(it)
	n.log.Info("copied on another computer", "from", c.Peer.Name, "bytes", it.size, "cleared", it.cleared, "fetched", it.have)
	if !it.cleared {
		n.offer()
		return
	}
	n.onBoard = false
	if wasOnBoard {
		n.schedule(job{clear: true})
	}
}

// offer puts the live content on the clipboard of this computer.
func (n *Node) offer() {
	it := n.live
	n.offered, n.onBoard, n.withdrawn = true, true, false
	n.schedule(job{read: func() (string, error) { return n.read(it) }})
}

// read gives the text of it to an application, and fetches it if needed.
func (n *Node) read(it *item) (string, error) {
	ch := make(chan result, 1)
	if err := n.do(func() { n.request(it, ch) }); err != nil {
		return "", err
	}
	select {
	case r := <-ch:
		return r.text, r.err
	case <-n.done:
		return "", errStopped
	}
}

func (n *Node) request(it *item, ch chan<- result) {
	switch {
	case it.have:
		ch <- result{text: it.text}
	case it.fetch != nil:
		it.fetch.waiting = append(it.fetch.waiting, ch)
	case it != n.live:
		ch <- result{err: errReplaced}
	default:
		n.lastFetch++
		it.fetch = &fetch{id: n.lastFetch, last: time.Now(), waiting: []chan<- result{ch}}
		n.fetches[n.lastFetch] = it
		conn := n.conns[it.origin]
		if conn == nil {
			n.endFetch(it, errOffline)
			return
		}
		n.log.Info("fetching the text", "from", conn.Peer.Name, "bytes", it.size)
		conn.Send(link.Message{Type: msgFetch, ID: it.fetch.id, Origin: it.origin, Time: it.time})
	}
}

// endFetch answers the applications that wait. If the fetch failed, the
// content goes off the clipboard, so that the next paste does not wait again.
func (n *Node) endFetch(it *item, err error) {
	for _, ch := range it.fetch.waiting {
		ch <- result{it.text, err}
	}
	delete(n.fetches, it.fetch.id)
	it.fetch = nil
	if err == nil {
		return
	}
	n.log.Warn("cannot fetch the text", "error", err)
	if it == n.live && n.onBoard {
		n.onBoard, n.withdrawn = false, true
		n.schedule(job{})
	}
}

// job is a change to the clipboard of this computer: an offer if read is set,
// else take our offer off. With clear, also remove what others copied.
type job struct {
	read  clip.ReadFunc
	clear bool
}

// schedule gives the worker a job. A waiting job that is not needed any more
// is dropped.
func (n *Node) schedule(j job) {
	select {
	case <-n.jobs:
	default:
	}
	n.jobs <- j
}

// work changes the clipboard outside the event loop, because the clipboard can
// wait for an application that waits for the event loop.
func (n *Node) work() {
	for {
		select {
		case <-n.done:
			return
		case j := <-n.jobs:
			for try := 1; ; try++ {
				err := n.apply(j)
				if err == nil {
					break
				}
				n.log.Warn("cannot change the clipboard", "error", err)
				if try == offerRetries || len(n.jobs) > 0 {
					break
				}
				time.Sleep(time.Second)
			}
		}
	}
}

func (n *Node) apply(j job) error {
	if j.read != nil {
		return n.board.Offer(j.read)
	}
	if j.clear {
		// Withdraw removes only our own content, so replace it first.
		if err := n.board.Offer(func() (string, error) { return "", nil }); err != nil {
			return err
		}
	}
	return n.board.Withdraw()
}
