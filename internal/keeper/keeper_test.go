//go:build linux

package keeper

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenga201/SeamlessClipboard/internal/update"
)

const healthy = 400 * time.Millisecond

// lab runs a keeper with shell scripts as programs. Each script writes its
// events to a file.
type lab struct {
	*testing.T
	dir     string
	keeper  *Keeper
	mu      sync.Mutex
	files   map[string][]byte
	private ed25519.PrivateKey
}

func newLab(t *testing.T) *lab {
	public, private, _ := ed25519.GenerateKey(nil)
	l := &lab{T: t, dir: t.TempDir(), files: map[string][]byte{}, private: private}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		b, ok := l.files[r.URL.Path]
		l.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
		}
		w.Write(b)
	}))
	t.Cleanup(server.Close)
	l.write("program", l.good("1.0.0"))
	l.write("config", "a")
	l.keeper = &Keeper{
		Program: l.path("program"), Config: l.path("config"), Bad: l.path("bad"),
		Version: "1.0.0", System: "test",
		Source:  update.Source{URL: server.URL, Key: public},
		Updates: func() bool { return true },
		Errors:  io.Discard, Log: slog.New(slog.NewTextHandler(t.Output(), nil)),
		Healthy: healthy, FirstCheck: healthy / 4, CheckEvery: 2 * healthy, RetryUpdate: healthy, MaxWait: time.Second, StopWait: time.Second,
	}
	return l
}

func (l *lab) path(name string) string { return filepath.Join(l.dir, name) }

func (l *lab) write(name, text string) {
	l.Helper()
	if err := os.WriteFile(l.path(name), []byte(text), 0o755); err != nil {
		l.Fatal(err)
	}
}

func (l *lab) read(name string) string {
	b, _ := os.ReadFile(l.path(name))
	return string(b)
}

// good is a program that works, and gives its version to the next start.
func (l *lab) good(version string) string {
	return "#!/bin/sh\nread -r state\necho \"" + version + " after:$state\" >>" + l.path("events") +
		"\ncat >/dev/null\necho " + version + "\n"
}

func (l *lab) publish(version, program string) {
	sum := sha256.Sum256([]byte(program))
	m, _ := json.Marshal(update.Manifest{Version: version, Files: map[string]update.File{
		"test": {Name: "p", SHA256: hex.EncodeToString(sum[:])}}})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files["/latest/download/"+update.ManifestName] = m
	l.files["/latest/download/"+update.SignatureName] = update.Sign(l.private, m)
	l.files["/download/v"+version+"/p"] = []byte(program)
}

// run gives a function that stops the keeper.
func (l *lab) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.keeper.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	l.Cleanup(stop)
	return stop
}

func (l *lab) expect(events ...string) {
	l.Helper()
	want := strings.Join(events, "\n") + "\n"
	for range 500 {
		if l.read("events") == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.Fatalf("events:\n%swant:\n%s", l.read("events"), want)
}

func TestCrashAndConfig(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.write("program", strings.Replace(l.good("1.0.0"), "cat", "[ -e "+l.path("ok")+" ] || { touch "+l.path("ok")+"; exit 1; }\ncat", 1))
	stop := l.run()
	l.expect("1.0.0 after:", "1.0.0 after:") // started again after a crash
	time.Sleep(20 * time.Millisecond)
	l.write("config", "b")
	l.expect("1.0.0 after:", "1.0.0 after:", "1.0.0 after:1.0.0")
	stop()
	time.Sleep(healthy)
	l.expect("1.0.0 after:", "1.0.0 after:", "1.0.0 after:1.0.0")
}

func TestUpdate(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.publish("1.0.1", l.good("1.0.1"))
	stop := l.run()
	l.expect("1.0.0 after:", "1.0.1 after:1.0.0")
	time.Sleep(4 * healthy)
	if old, _ := filepath.Glob(l.path("program.*")); len(old) > 0 {
		t.Errorf("old files are still there: %v", old)
	}
	l.publish("1.0.0", l.good("older"))
	time.Sleep(4 * healthy)
	stop()
	l.expect("1.0.0 after:", "1.0.1 after:1.0.0")
}

func TestBadVersionGoesBack(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	stop := l.run()
	l.expect("1.0.0 after:")
	time.Sleep(2 * healthy) // it works now
	l.publish("1.0.1", "#!/bin/sh\necho broken >>"+l.path("events")+"\nexit 1\n")
	l.expect("1.0.0 after:", "broken", "1.0.0 after:")
	time.Sleep(6 * healthy)
	if l.read("bad") != "1.0.1" {
		t.Errorf("bad version is %q", l.read("bad"))
	}
	l.expect("1.0.0 after:", "broken", "1.0.0 after:") // it is not tried again

	l.publish("1.0.2", "not a program")
	time.Sleep(6 * healthy)
	if l.read("bad") != "1.0.2" || l.read("program") != l.good("1.0.0") {
		t.Errorf("a file that is not a program: bad version %q", l.read("bad"))
	}
	l.publish("1.0.3", l.good("1.0.3"))
	l.expect("1.0.0 after:", "broken", "1.0.0 after:", "1.0.0 after:1.0.0", "1.0.3 after:1.0.0")
	stop()
}

func TestUpdatesOff(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.keeper.Updates = func() bool { return false }
	l.publish("1.0.1", l.good("1.0.1"))
	stop := l.run()
	time.Sleep(4 * healthy)
	stop()
	l.expect("1.0.0 after:")
}

// Not parallel: it changes the clock of all keepers.
func TestCheckAfterSleep(t *testing.T) {
	var slept atomic.Int64
	real := wallClock
	wallClock = func() time.Time { return real().Add(time.Duration(slept.Load())) }
	defer func() { wallClock = real }()
	l := newLab(t)
	l.keeper.CheckEvery, l.keeper.RetryUpdate = time.Hour, time.Hour
	stop := l.run()
	l.expect("1.0.0 after:")
	time.Sleep(2 * healthy) // the first check finds nothing
	l.publish("1.0.1", l.good("1.0.1"))
	time.Sleep(2 * healthy)
	l.expect("1.0.0 after:")
	slept.Store(int64(2 * time.Hour))
	l.expect("1.0.0 after:", "1.0.1 after:1.0.0")
	stop()
}

func TestLogFile(t *testing.T) {
	l := &LogFile{Path: filepath.Join(t.TempDir(), "log"), Max: 10}
	for _, line := range []string{"one\n", "two\n", "three\n", "four\n"} {
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	now, _ := os.ReadFile(l.Path)
	old, _ := os.ReadFile(l.Path + ".old")
	if string(old) != "three\n" || string(now) != "four\n" {
		t.Errorf("log %q, old %q", now, old)
	}
}
