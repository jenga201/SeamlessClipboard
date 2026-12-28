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
	text    string        // what an application copied
	read    clip.ReadFunc // what the node offers
	reads   int
	offers  int
	changes chan clip.Change
}

func (b *board) Name() string                { return "test" }
func (b *board) Changes() <-chan clip.Change { return b.changes }
func (b *board) Err() error                  { return nil }

func (b *board) Offer(read clip.ReadFunc) error {
	b.mu.Lock()
	b.text, b.read = "", read
	b.offers++
	b.mu.Unlock()
	b.changes <- clip.Change{Own: true}
	return nil
}

func (b *board) Withdraw() error {
	b.mu.Lock()
	had := b.read != nil
	b.read = nil
	b.mu.Unlock()
	if had {
		b.changes <- clip.Change{Own: true}
	}
	return nil
}

func (b *board) copy(text string) {
	b.mu.Lock()
	b.text, b.read = text, nil
	b.mu.Unlock()
	b.changes <- clip.Change{Text: text, HasText: true}
}

func (b *board) clear() {
	b.mu.Lock()
	b.text, b.read = "", nil
	b.mu.Unlock()
	b.changes <- clip.Change{Cleared: true}
}

func (b *board) paste() string {
	b.mu.Lock()
	text, read := b.text, b.read
	if read != nil {
		b.reads++
	}
	b.mu.Unlock()
	if read != nil {
		text, _ = read()
	}
	return text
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
	l, err := link.New(c.id, c.addr, c.peer, n.Handler(), log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { l.Run(ctx) })
	wg.Go(func() { n.Run(ctx) })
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
	var got string
	for range 1500 {
		if got = c.paste(); got == want {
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

func TestClear(t *testing.T) {
	all := group(t, 3)
	startAll(t, all)
	all[0].copy("password")
	all[1].expect(t, "password")
	all[2].expect(t, "password")
	all[1].clear()
	for _, c := range all {
		c.expect(t, "")
	}
}

func TestImageStaysLocal(t *testing.T) {
	all := group(t, 2)
	startAll(t, all)
	all[0].copy("text")
	all[1].expect(t, "text")
	// An image is not shared yet. Clearing it must not clear the others.
	all[1].changes <- clip.Change{Types: []string{"image/png"}}
	all[1].clear()
	time.Sleep(200 * time.Millisecond)
	all[0].expect(t, "text")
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
