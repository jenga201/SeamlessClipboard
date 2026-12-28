// Package clip watches and sets the clipboard from a background process.
//
// On Linux it has two backends. The Wayland backend uses the data-control
// protocol, which needs no window and no focus. The X11 backend uses XFixes,
// and also covers GNOME on Wayland, where it talks to Xwayland. On Windows it
// uses a message-only window.
package clip

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// Marker is an extra format on everything this program puts on the clipboard.
// It lets the program recognise its own content and not send it back.
const Marker = "application/x-seamless-clipboard"

// stallTimeout ends a transfer when the other side stops answering.
const stallTimeout = 5 * time.Second

var errStalled = errors.New("the application did not answer")

// Change is one clipboard change.
type Change struct {
	Types   []string // offered formats
	Text    string   // plain text, with \n line ends
	HasText bool     // Text was read; false for images and files
	Cleared bool     // the clipboard was cleared on purpose
	Own     bool     // this program set the content
	Err     error    // the text could not be read
}

// ReadFunc gives the text of an offer. It is called when an application asks
// for the text, possibly several times and at the same time.
type ReadFunc func() (string, error)

// Clipboard is a connection to the clipboard. The process must keep running
// while its content is on the clipboard.
type Clipboard interface {
	Name() string

	// Changes gives each change after Open, but not the content from before.
	// It is closed when the connection ends.
	Changes() <-chan Change

	// Offer puts text on the clipboard. An application that pastes waits
	// until read returns, and gets nothing if it returns an error.
	Offer(read ReadFunc) error

	// Withdraw empties the clipboard if it still has the last offer.
	Withdraw() error

	// Err tells why Changes was closed.
	Err() error
}

func newChange(types []string) Change {
	return Change{Types: types, Own: slices.Contains(types, Marker)}
}

// normalize makes text the same on all systems: valid UTF-8 with \n line ends,
// and without the ending zero that some applications add.
func normalize(b []byte) string {
	s := strings.ToValidUTF8(string(b), "\uFFFD")
	s = strings.TrimRight(s, "\x00")
	return strings.ReplaceAll(s, "\r\n", "\n")
}
