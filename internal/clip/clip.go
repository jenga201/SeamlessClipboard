// Package clip watches and sets the clipboard from a background process.
//
// On Linux it has two backends. The Wayland backend uses the data-control
// protocol, which needs no window and no focus. The X11 backend uses XFixes,
// and also covers GNOME on Wayland, where it talks to Xwayland. On Windows it
// uses a message-only window.
package clip

import (
	"errors"
	"io"
	"slices"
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
	Types []string          // formats of the system
	Data  map[string][]byte // content, by the names in Formats; empty for files
	Own   bool              // this program set the content
	Err   error             // there is content for Data, but it could not be read
}

// Offer is content for the clipboard.
type Offer struct {
	Formats []string
	Slow    bool // not all content is on this computer yet

	// Read writes the content in one format. It is called when an application
	// asks for it, possibly several times and at the same time. It must stop
	// when a write fails: the application does not want the rest.
	Read func(format string, w io.Writer) error
}

// Clipboard is a connection to the clipboard. The process must keep running
// while its content is on the clipboard.
type Clipboard interface {
	Name() string

	// Changes gives each change after Open, but not the content from before.
	// It is closed when the connection ends.
	Changes() <-chan Change

	// Offer puts content on the clipboard. An application that pastes waits
	// for Read. If Read fails before it wrote anything, the application gets
	// nothing.
	Offer(Offer) error

	// Withdraw empties the clipboard if it still has the last offer.
	Withdraw() error

	// Err tells why Changes was closed.
	Err() error
}

func newChange(types []string) Change {
	return Change{Types: types, Own: slices.Contains(types, Marker), Data: map[string][]byte{}}
}

// add keeps content that was read. An error counts only if nothing else can be
// read: some applications offer formats that they cannot give.
func (c *Change) add(format string, data []byte, err error) {
	if err == nil && len(data) > 0 {
		c.Data[format] = data
		c.Err = nil
	} else if len(c.Data) == 0 && c.Err == nil {
		c.Err = err
	}
}
