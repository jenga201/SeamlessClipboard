// Package node decides which computer has the live clipboard content, and
// moves that content.
//
// A copy goes to all other computers as an announcement, with the formats that
// it has. Short content is inside the announcement. Longer content stays on the
// computer where it was copied, until an application on another computer asks
// for it.
package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
	"github.com/jenga201/SeamlessClipboard/internal/link"
)

// Message types.
const (
	msgHello    = "hello"    // Origin and Time of the live content the sender knows
	msgAnnounce = "announce" // new live content in Parts; Size is the size of the text
	msgOffer    = "offer"    // the same, without text
	msgFetch    = "fetch"    // asks for the content of Origin and Time in one Format
	msgData     = "data"     // a piece of the content for fetch ID
	msgEnd      = "end"      // the end of the content for fetch ID, or an Error
	msgCancel   = "cancel"   // nobody needs the content for fetch ID any more
)

// Version 0.1 only knows text. It ignores offer and cancel, and sends no Parts
// and no Format.

const (
	chunkSize    = 64 << 10
	stallTimeout = 5 * time.Second // a fetch without data for this long fails
	offerRetries = 5
	stopTimeout  = 30 * time.Second // for transfers that run when the node must stop
	stopLinger   = time.Second      // for the last data of a transfer to go out
)

var (
	errOffline   = errors.New("the computer with the content is not connected")
	errStalled   = errors.New("the computer with the content does not answer")
	errReplaced  = errors.New("something else was copied")
	errWrongSize = errors.New("the content has the wrong size")
	errStopped   = errors.New("the program is stopping")
)

// item is one copy. Items are not changed, except for the fields that say so.
type item struct {
	origin string // fingerprint of the computer where it was copied
	time   int64  // when, in nanoseconds
	parts  []*part
}

// part is an item in one format.
type part struct {
	format string
	size   int

	data  []byte // changes once, when it is fetched
	have  bool   // data is here
	fetch *fetch // running fetch
}

func (it *item) part(format string) *part {
	for _, p := range it.parts {
		if p.format == format {
			return p
		}
	}
	return nil
}

func (it *item) size() (sum int) {
	for _, p := range it.parts {
		sum += p.size
	}
	return sum
}

// complete tells if all content is here.
func (it *item) complete() bool {
	return !slices.ContainsFunc(it.parts, func(p *part) bool { return !p.have })
}

func (it *item) formats() []string {
	var all []string
	for _, p := range it.parts {
		all = append(all, p.format)
	}
	return all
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

// fetch is content that comes from another computer.
type fetch struct {
	id      uint64
	item    *item
	part    *part
	last    time.Time // when data came
	readers int
	stream  *stream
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
	fetches   map[uint64]*fetch      // running fetches; the item can be replaced already
	sends     map[send]chan struct{} // running answers to other computers; closed to stop one
	offered   bool                   // the live content was put on the clipboard by us
	onBoard   bool                   // the live content is on the clipboard of this computer
	withdrawn bool                   // the live content was taken off, because it cannot be fetched
	conns     map[string]*link.Conn
	lastFetch uint64
	busy      time.Time // when the last transfer ended
}

// send identifies an answer to another computer.
type send struct {
	conn *link.Conn
	id   uint64
}

// State is what the next process needs to go on without a new copy. It has the
// clipboard content, so it must not be written to a file.
type State struct {
	Origin  string      `json:"origin"`
	Time    int64       `json:"time"`
	Parts   []StatePart `json:"parts"`
	Offered bool        `json:"offered"` // the clipboard has it from us, or should have it
}

// StatePart is the content in one format. Data is nil if it is not here.
type StatePart struct {
	Format string `json:"format"`
	Size   int    `json:"size"`
	Data   []byte `json:"data"`
}

// New makes a node. Content up to inline bytes goes along with the announcement.
func New(self string, inline int, board clip.Clipboard, log *slog.Logger) *Node {
	return &Node{
		self: self, inline: inline, board: board, log: log,
		events:  make(chan func(), 64),
		done:    make(chan struct{}),
		jobs:    make(chan job, 1),
		conns:   map[string]*link.Conn{},
		fetches: map[uint64]*fetch{},
		sends:   map[send]chan struct{}{},
	}
}

// State gives the state after Run. It is nil if nothing was copied.
func (n *Node) State() *State {
	it := n.live
	if it == nil {
		return nil
	}
	s := &State{Origin: it.origin, Time: it.time, Offered: n.withdrawn || n.offered && n.onBoard}
	for _, p := range it.parts {
		s.Parts = append(s.Parts, StatePart{p.format, p.size, p.data})
	}
	return s
}

// Resume goes on from the state of an earlier process. Call it before Run.
func (n *Node) Resume(s *State) {
	it := &item{origin: s.Origin, time: s.Time}
	for _, p := range s.Parts {
		it.parts = append(it.parts, &part{format: p.Format, size: p.Size, data: p.Data, have: p.Data != nil})
	}
	if len(it.parts) == 0 {
		return // from version 0.1
	}
	n.setLive(it)
	if s.Offered {
		n.offer()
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

// Run works until ctx ends or the clipboard is lost. Running transfers can
// finish first, so the link must live longer than ctx.
func (n *Node) Run(ctx context.Context) error {
	defer func() {
		for _, f := range n.fetches {
			f.stream.end(errStopped)
		}
		close(n.done)
	}()
	go n.work()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	stop := ctx.Done()
	var deadline <-chan time.Time
	for {
		if stop == nil && len(n.sends) == 0 && len(n.fetches) == 0 && time.Since(n.busy) > stopLinger {
			return nil
		}
		select {
		case <-stop:
			stop, deadline = nil, time.After(stopTimeout)
		case <-deadline:
			return nil
		case c, ok := <-n.board.Changes():
			if !ok {
				return n.board.Err()
			}
			n.changed(c)
		case f := <-n.events:
			f()
		case now := <-tick.C:
			for _, f := range n.fetches {
				if now.Sub(f.last) > stallTimeout {
					n.endFetch(f, errStalled)
				}
			}
		}
	}
}

// changed handles a change of the clipboard on this computer.
func (n *Node) changed(c clip.Change) {
	switch {
	case c.Own:
		// Our offer can come just after a local copy and hide it. The local
		// copy is newer, so put it back.
		if n.live != nil && n.live.origin == n.self && !n.offered {
			n.offer()
		}
		return
	case c.Err != nil:
		n.log.Warn("cannot read the copied content", "error", c.Err)
		n.onBoard, n.withdrawn = false, false
		return
	case len(c.Data) == 0:
		// Files, or an empty clipboard. A clear stays on this computer:
		// someone can still use the content on another one.
		n.onBoard, n.withdrawn = false, false
		return
	case n.live != nil && n.live.origin != n.self && n.live.same(c.Data):
		// Content from another computer again, from a clipboard history tool.
		// Sharing it could go back and forth without end.
		n.onBoard, n.withdrawn = true, false
		return
	}
	it := &item{origin: n.self}
	for _, f := range clip.Formats {
		if data, ok := c.Data[f]; ok {
			it.parts = append(it.parts, &part{format: f, size: len(data), data: data, have: true})
		}
	}
	it.time = time.Now().UnixNano()
	if n.live != nil && it.time <= n.live.time {
		it.time = n.live.time + 1
	}
	n.setLive(it)
	n.onBoard = true
	n.log.Info("copied here", "bytes", it.size(), "formats", it.formats())
	for _, conn := range n.conns {
		conn.Send(n.announcement())
	}
}

func (n *Node) setLive(it *item) {
	n.live = it
	n.offered, n.withdrawn = false, false
}

// same tells if data has the same text, or the same image if there is no text.
// History tools can drop formats, and can write an image in another way.
func (it *item) same(data map[string][]byte) bool {
	if p := it.part(clip.Text); p != nil || data[clip.Text] != nil {
		return p != nil && p.have && bytes.Equal(p.data, data[clip.Text])
	}
	if p := it.part(clip.PNG); p != nil && data[clip.PNG] != nil {
		return p.have && clip.SameImage(p.data, data[clip.PNG])
	}
	for _, p := range it.parts {
		if p.have && bytes.Equal(p.data, data[p.format]) {
			return true
		}
	}
	return false
}

func (n *Node) announcement() link.Message {
	it := n.live
	m := link.Message{Type: msgOffer, Origin: it.origin, Time: it.time}
	if text := it.part(clip.Text); text != nil {
		m.Type, m.Size = msgAnnounce, text.size
	}
	// The smallest go along first, so that as many as possible are there
	// before a paste.
	parts := slices.SortedStableFunc(slices.Values(it.parts), func(a, b *part) int { return a.size - b.size })
	for _, p := range parts {
		here := p.have && len(m.Body)+p.size <= n.inline
		if here {
			m.Body = append(m.Body, p.data...)
		}
		m.Parts = append(m.Parts, link.Part{Format: p.format, Size: p.size, Here: here})
	}
	return m
}

// received makes an item from an announcement. It is nil if the announcement
// is wrong.
func received(m link.Message) *item {
	it := &item{origin: m.Origin, time: m.Time}
	if m.Parts == nil { // from version 0.1
		m.Parts = []link.Part{{Format: clip.Text, Size: m.Size, Here: len(m.Body) == m.Size}}
	}
	body := m.Body
	for _, p := range m.Parts {
		if p.Size < 0 || p.Here && p.Size > len(body) {
			return nil
		}
		// A newer version can have formats that this one does not know.
		if slices.Contains(clip.Formats, p.Format) && it.part(p.Format) == nil {
			q := &part{format: p.Format, size: p.Size, have: p.Here}
			if p.Here {
				q.data = body[:p.Size:p.Size]
			}
			it.parts = append(it.parts, q)
		}
		if p.Here {
			body = body[p.Size:]
		}
	}
	if len(it.parts) == 0 {
		return nil
	}
	return it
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
	for _, f := range n.fetches {
		if f.item.origin == fp {
			n.endFetch(f, errOffline)
		}
	}
}

func (n *Node) message(c *link.Conn, m link.Message) {
	switch m.Type {
	case msgHello:
		if n.live != nil && n.live.newer(&item{origin: m.Origin, time: m.Time}) {
			c.Send(n.announcement())
		}
	case msgAnnounce, msgOffer:
		n.announced(c, m)
	case msgFetch:
		format := m.Format
		if format == "" { // from version 0.1
			format = clip.Text
		}
		var p *part
		if it := n.live; it != nil && it.origin == m.Origin && it.time == m.Time {
			p = it.part(format)
		}
		if p == nil || !p.have {
			c.Send(link.Message{Type: msgEnd, ID: m.ID, Error: errReplaced.Error()})
			return
		}
		n.log.Info("sending", "to", c.Peer.Name, "format", format, "bytes", p.size)
		key, stop := send{c, m.ID}, make(chan struct{})
		n.sends[key] = stop
		go func() {
			sendAll(c, m.ID, p.data, stop)
			n.do(func() { delete(n.sends, key); n.busy = time.Now() })
		}()
	case msgCancel:
		if stop := n.sends[send{c, m.ID}]; stop != nil {
			close(stop)
			n.sends[send{c, m.ID}] = nil // it is deleted when it ends
		}
	case msgData, msgEnd:
		f := n.fetches[m.ID]
		if f == nil {
			return // it failed or was cancelled
		}
		size := f.stream.add(m.Body)
		f.last = time.Now()
		switch {
		case size > f.part.size:
			n.endFetch(f, errWrongSize)
		case m.Type == msgData:
		case m.Error != "":
			n.endFetch(f, errors.New(m.Error))
		case size != f.part.size:
			n.endFetch(f, errWrongSize)
		default:
			f.part.data, f.part.have = f.stream.data, true
			n.endFetch(f, nil)
		}
	}
}

func sendAll(c *link.Conn, id uint64, data []byte, stop <-chan struct{}) {
	for piece := range slices.Chunk(data, chunkSize) {
		select {
		case <-stop:
			return
		default:
		}
		if c.SendBulk(link.Message{Type: msgData, ID: id, Body: piece}) != nil {
			return
		}
	}
	c.SendBulk(link.Message{Type: msgEnd, ID: id})
}

// announced handles a copy on another computer.
func (n *Node) announced(c *link.Conn, m link.Message) {
	it := received(m)
	if it == nil || !it.newer(n.live) {
		return
	}
	n.setLive(it)
	n.log.Info("copied on another computer", "from", c.Peer.Name, "bytes", it.size(), "formats", it.formats(),
		"complete", it.complete())
	n.offer()
}

// offer puts the live content on the clipboard of this computer.
func (n *Node) offer() {
	it := n.live
	n.offered, n.onBoard, n.withdrawn = true, true, false
	n.schedule(job{&clip.Offer{
		Formats: it.formats(),
		Slow:    !it.complete() && it.size() > n.inline,
		Read:    func(format string, w io.Writer) error { return n.read(it, format, w) },
	}})
}

// read gives an item to an application, and fetches it if needed.
func (n *Node) read(it *item, format string, w io.Writer) error {
	type answer struct {
		data  []byte
		fetch *fetch
		err   error
	}
	ch := make(chan answer, 1)
	if err := n.do(func() {
		data, f, err := n.request(it, format)
		ch <- answer{data, f, err}
	}); err != nil {
		return err
	}
	var a answer
	select {
	case a = <-ch:
	case <-n.done:
		return errStopped
	}
	if a.err != nil {
		return a.err
	}
	if a.fetch == nil {
		_, err := w.Write(a.data)
		return err
	}
	// Half an image is of no use to an application, and does no harm. Half a
	// text looks like a good paste, so text waits until it is complete.
	err := a.fetch.stream.copy(w, format != clip.PNG)
	n.do(func() { n.leave(a.fetch) })
	return err
}

// request gives the data, or the fetch that gets it.
func (n *Node) request(it *item, format string) ([]byte, *fetch, error) {
	p := it.part(format)
	switch {
	case p == nil:
		return nil, nil, errors.New("there is no such format")
	case p.have:
		return p.data, nil, nil
	case p.fetch != nil:
		p.fetch.readers++
		return nil, p.fetch, nil
	case it != n.live:
		return nil, nil, errReplaced
	}
	n.lastFetch++
	f := &fetch{id: n.lastFetch, item: it, part: p, last: time.Now(), readers: 1, stream: newStream()}
	p.fetch, n.fetches[f.id] = f, f
	conn := n.conns[it.origin]
	if conn == nil {
		n.endFetch(f, errOffline)
		return nil, nil, errOffline
	}
	n.log.Info("fetching", "from", conn.Peer.Name, "format", format, "bytes", p.size)
	conn.Send(link.Message{Type: msgFetch, ID: f.id, Origin: it.origin, Time: it.time, Format: format})
	return nil, f, nil
}

// leave stops a fetch that nobody reads any more.
func (n *Node) leave(f *fetch) {
	f.readers--
	if f.readers > 0 || n.fetches[f.id] != f {
		return
	}
	n.log.Info("the application stopped reading", "format", f.part.format)
	n.removeFetch(f)
	if conn := n.conns[f.item.origin]; conn != nil {
		conn.Send(link.Message{Type: msgCancel, ID: f.id})
	}
}

func (n *Node) removeFetch(f *fetch) {
	n.busy = time.Now()
	delete(n.fetches, f.id)
	f.part.fetch = nil
}

// endFetch tells the applications that wait. If the fetch failed, the content
// goes off the clipboard, so that the next paste does not wait again.
func (n *Node) endFetch(f *fetch, err error) {
	n.removeFetch(f)
	f.stream.end(err)
	if err == nil {
		return
	}
	n.log.Warn("cannot fetch", "format", f.part.format, "error", err)
	if f.item == n.live && n.onBoard {
		n.onBoard, n.withdrawn = false, true
		n.schedule(job{})
	}
}

// job is a change to the clipboard of this computer: an offer, or if there is
// none, take our offer off.
type job struct {
	offer *clip.Offer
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
	if j.offer != nil {
		return n.board.Offer(*j.offer)
	}
	return n.board.Withdraw()
}
