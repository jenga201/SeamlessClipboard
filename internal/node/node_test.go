package node

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/clip"
	"github.com/jenga201/SeamlessClipboard/internal/link"
)

// board is a clipboard in memory.
type board struct {
	mu      sync.Mutex
	data    map[string][]byte // what an application copied
	offer   *clip.Offer       // what the node offers
	offers  int
	changes chan clip.Change
}

func (b *board) Name() string                { return "test" }
func (b *board) Changes() <-chan clip.Change { return b.changes }
func (b *board) Err() error                  { return nil }

func (b *board) Offer(o clip.Offer) error {
	b.mu.Lock()
	b.data, b.offer = nil, &o
	b.offers++
	b.mu.Unlock()
	b.changes <- clip.Change{Own: true}
	return nil
}

func (b *board) Withdraw() error {
	b.mu.Lock()
	had := b.offer != nil
	b.offer = nil
	b.mu.Unlock()
	if had {
		b.changes <- clip.Change{Own: true}
	}
	return nil
}

func (b *board) copyAll(data map[string][]byte) {
	b.mu.Lock()
	b.data, b.offer = data, nil
	b.mu.Unlock()
	b.changes <- clip.Change{Data: data}
}

func (b *board) copy(text string) { b.copyAll(map[string][]byte{clip.Text: []byte(text)}) }

func (b *board) clear() { b.copyAll(nil) }

func (b *board) paste() string { return b.pasteAs(clip.Text) }

func (b *board) pasteAs(format string) string {
	b.mu.Lock()
	data, offer := b.data[format], b.offer
	b.mu.Unlock()
	if offer == nil {
		return string(data)
	}
	var out strings.Builder
	if offer.Read(format, &out) != nil {
		return ""
	}
	return out.String()
}

func (b *board) count() (offers int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.offers
}

type computer struct {
	*board
	id   *link.Identity
	addr string
	peer []link.Peer
	stop func()

	node   *Node
	resume *State
}

// group makes computers that all know each other. They are not started yet.
func group(t *testing.T, count int) []*computer {
	t.Helper()
	var all []*computer
	for range count {
		path := filepath.Join(t.TempDir(), "key.pem")
		if err := link.NewKey(path); err != nil {
			t.Fatal(err)
		}
		id, err := link.LoadIdentity(path)
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
		all = append(all, &computer{id: id, addr: ln.Addr().String(),
			board: &board{changes: make(chan clip.Change, 64)}})
	}
	for _, c := range all {
		for _, p := range all {
			if p != c {
				c.peer = append(c.peer, link.Peer{Name: p.addr, Address: p.addr, Fingerprint: p.id.Fingerprint})
			}
		}
	}
	return all
}

const inline = 1000

// start runs a computer until the test ends or c.stop is called.
func (c *computer) start(t *testing.T) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := New(c.id.Fingerprint, inline, c.board, log)
	if c.node = n; c.resume != nil {
		n.Resume(c.resume)
	}
	l, err := link.New(c.id, c.addr, c.peer, n.Handler(), log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	linkCtx, cancelLink := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { l.Run(linkCtx) })
	wg.Go(func() { n.Run(ctx); cancelLink() })
	c.stop = func() { cancel(); wg.Wait() }
	t.Cleanup(c.stop)
}

func startAll(t *testing.T, all []*computer) {
	for _, c := range all {
		c.start(t)
	}
	// All are connected when a copy on each one reaches all others.
	for i, c := range all {
		c.copy(strings.Repeat("ready", i+1))
		for _, other := range all {
			other.expect(t, strings.Repeat("ready", i+1))
		}
	}
}

func (c *computer) expect(t *testing.T, want string) {
	t.Helper()
	c.expectAs(t, clip.Text, want)
}

func (c *computer) expectAs(t *testing.T, format, want string) {
	t.Helper()
	var got string
	for range 1500 {
		if got = c.pasteAs(format); got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pasted %.40q (%d bytes), want %.40q (%d bytes)", got, len(got), want, len(want))
}

func TestCopyReachesAll(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	for i, c := range all {
		text := strings.Repeat("x", i+10)
		c.copy(text)
		for _, other := range all {
			other.expect(t, text)
		}
	}
}

func TestNoEcho(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	before := []int{all[0].count(), all[1].count(), all[2].count()}
	all[0].copy("once")
	all[1].expect(t, "once")
	all[2].expect(t, "once")
	all[1].copy("once") // a clipboard history tool takes the content over
	time.Sleep(300 * time.Millisecond)
	for i, want := range []int{0, 1, 1} {
		if got := all[i].count() - before[i]; got != want {
			t.Errorf("computer %d: %d offers for one copy, want %d", i, got, want)
		}
	}
}

func TestLargeTextMovesAtPaste(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	large := strings.Repeat("0123456789", 1<<20)
	before := all[1].count()
	all[0].copy(large)
	for all[1].count() == before {
		time.Sleep(10 * time.Millisecond)
	}
	// Several applications can ask at the same time.
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if got := all[1].paste(); got != large {
				t.Errorf("pasted %d bytes, want %d", len(got), len(large))
			}
		})
	}
	wg.Wait()

	// The text is here now, so it does not need the first computer again.
	all[0].stop()
	all[1].expect(t, large)
	if got := all[2].paste(); got != "" {
		t.Errorf("a computer without the text pasted %d bytes", len(got))
	}
	// The failed paste took the offer away. It comes back with the computer.
	all[2].copy("local")
	all[2].expect(t, "local")
	all[1].expect(t, "local")
}

func TestOfferReturnsWithItsComputer(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	large := strings.Repeat("y", 10*inline)
	before := all[1].count()
	all[0].copy(large)
	for all[1].count() == before {
		time.Sleep(10 * time.Millisecond)
	}
	// Break the connection, but keep the first computer running.
	all[1].stop()
	all[1].start(t)
	all[1].expect(t, large)
}

func TestLatestWinsAfterReconnect(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	all[1].stop()
	all[0].copy("copied while the other was off")
	all[1].start(t)
	all[1].expect(t, "copied while the other was off")
}

// restart replaces the program, as an update does.
func (c *computer) restart(t *testing.T) {
	c.stop()
	c.resume = c.node.State()
	c.start(t)
}

func TestRestartKeepsContent(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	large := strings.Repeat("r", 10*inline)
	all[0].copy(large)
	time.Sleep(200 * time.Millisecond)

	// The computer with the content still has it for the others.
	before := all[0].count()
	all[0].restart(t)
	all[1].expect(t, large)
	if all[0].count() != before {
		t.Error("the restart replaced the local clipboard")
	}

	// A computer that only offers it goes on to offer it.
	all[1].restart(t)
	all[1].expect(t, large)

	// Something that is not shared, such as an image, stays on the clipboard.
	all[1].clear()
	time.Sleep(100 * time.Millisecond)
	before = all[1].count()
	all[1].restart(t)
	time.Sleep(4 * time.Second) // longer than a reconnect
	if all[1].count() != before {
		t.Error("the restart replaced content that is not shared")
	}
}

func TestFormats(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	large := strings.Repeat("p", 100*inline)
	all[0].copyAll(map[string][]byte{clip.Text: []byte("text"), clip.HTML: []byte("<b>text</b>"), clip.PNG: []byte(large)})
	for _, c := range all[1:] {
		c.expect(t, "text")
		c.expectAs(t, clip.HTML, "<b>text</b>")
		c.expectAs(t, clip.PNG, large)
		if got := c.pasteAs(clip.RTF); got != "" {
			t.Errorf("pasted %q in a format that was not copied", got)
		}
	}
	// An image without text replaces the text.
	all[1].copyAll(map[string][]byte{clip.PNG: []byte("small image")})
	all[0].expectAs(t, clip.PNG, "small image")
	all[2].expectAs(t, clip.PNG, "small image")
	all[2].expect(t, "")
	// A history tool takes it over. That is not a new copy.
	before := all[0].count()
	all[2].copyAll(map[string][]byte{clip.PNG: []byte("small image")})
	time.Sleep(200 * time.Millisecond)
	if all[0].count() != before {
		t.Error("the image came back as a new copy")
	}
}

func TestOnlyNeededFormatMoves(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	before := all[1].count()
	all[0].copyAll(map[string][]byte{clip.Text: []byte("text"), clip.PNG: []byte(strings.Repeat("p", 10*inline))})
	for all[1].count() == before {
		time.Sleep(10 * time.Millisecond)
	}
	all[1].expect(t, "text")
	have := make(chan [2]bool, 1)
	all[1].node.do(func() {
		it := all[1].node.live
		have <- [2]bool{it.part(clip.Text).have, it.part(clip.PNG).have}
	})
	if got := <-have; got != [2]bool{true, false} {
		t.Errorf("text and image are here: %v", got)
	}
}

// fullPipe is an application that stops reading after a while.
type fullPipe struct{ left int }

func (w *fullPipe) Write(b []byte) (int, error) {
	if w.left -= len(b); w.left < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(b), nil
}

func TestStopsWithApplication(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	large := strings.Repeat("0123456789", 20<<20)
	before := all[1].count()
	all[0].copyAll(map[string][]byte{clip.PNG: []byte(large)})
	for all[1].count() == before {
		time.Sleep(10 * time.Millisecond)
	}
	if err := all[1].offer.Read(clip.PNG, &fullPipe{left: 1 << 20}); err != io.ErrClosedPipe {
		t.Fatalf("read ended with %v", err)
	}
	for range 100 {
		if all[0].sending() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if all[0].sending() != 0 {
		t.Error("the transfer goes on")
	}
	have := make(chan bool, 1)
	all[1].node.do(func() { have <- all[1].node.live.part(clip.PNG).have })
	if <-have {
		t.Error("the transfer was not stopped")
	}
	all[1].expectAs(t, clip.PNG, large) // another paste works
}

func TestReceived(t *testing.T) {
	old := received(link.Message{Origin: "a", Time: 1, Size: 4, Body: []byte("text")})
	if old == nil || string(old.part(clip.Text).data) != "text" {
		t.Error("an announcement of version 0.1 was not understood")
	}
	late := received(link.Message{Origin: "a", Time: 1, Size: 4})
	if late == nil || late.part(clip.Text).have {
		t.Error("an announcement of version 0.1 without the text was not understood")
	}
	for _, parts := range [][]link.Part{
		{{Format: clip.Text, Size: 5, Here: true}}, {{Format: clip.Text, Size: -1}}, {{Format: "new/format", Size: 1}}, {},
	} {
		if received(link.Message{Parts: parts, Body: []byte("text")}) != nil {
			t.Errorf("%+v was accepted", parts)
		}
	}
}

func TestStopWaitsForTransfer(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	large := strings.Repeat("0123456789", 5<<20)
	before := all[1].count()
	all[0].copy(large)
	for all[1].count() == before {
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan string)
	go func() { done <- all[1].paste() }()
	for all[0].sending() == 0 {
		time.Sleep(time.Millisecond)
	}
	all[0].stop()
	if got := <-done; got != large {
		t.Errorf("pasted %d bytes, want %d", len(got), len(large))
	}
}

// sending counts the running answers.
func (c *computer) sending() int {
	count := make(chan int, 1)
	c.node.do(func() { count <- len(c.node.sends) })
	return <-count
}

func TestClearStaysLocal(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	all[0].copy("password")
	all[1].expect(t, "password")
	all[2].expect(t, "password")
	all[0].clear()
	all[1].clear()
	time.Sleep(200 * time.Millisecond)
	all[0].expect(t, "")
	all[1].expect(t, "")
	all[2].expect(t, "password")

	// The same copy again reaches the computer that was cleared.
	all[0].copy("password")
	all[1].expect(t, "password")
}

func TestNewer(t *testing.T) {
	a, b := &item{origin: "a", time: 5}, &item{origin: "b", time: 5}
	if !a.newer(b) || b.newer(a) || a.newer(a) || !a.newer(nil) {
		t.Error("copies at the same time need one winner")
	}
	if b.time = 6; !b.newer(a) || a.newer(b) {
		t.Error("the later copy must win")
	}
}
