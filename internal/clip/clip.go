// Package clip watches and sets the Linux clipboard from a background process.
//
// It has two backends. The Wayland backend uses the data-control protocol,
// which needs no window and no focus. The X11 backend uses XFixes, and also
// covers GNOME on Wayland, where it talks to Xwayland.
package clip

import (
	"errors"
	"fmt"
	"slices"
)

// Marker is an extra format on everything this program puts on the clipboard.
// It lets the program recognise its own content and not send it back.
const Marker = "application/x-seamless-clipboard"

// maxText is the most text that is read.
const maxText = 1 << 20

// textTypes are the plain text formats, best first.
var textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"}

// Change is one clipboard change.
type Change struct {
	Types []string // offered formats
	Text  string   // plain text, if there is any and it was read
	Own   bool     // this program set the content
	Err   error    // the content could not be read
}

// Clipboard is a connection to the clipboard.
type Clipboard interface {
	Name() string
	Changes() <-chan Change // closed when the connection ends

	// Offer puts text on the clipboard. The text itself is not needed yet: read
	// is called, in its own goroutine, each time an application asks for it.
	// The process must keep running to answer.
	Offer(read func() (string, error)) error

	Err() error // why Changes was closed
}

var errTooLarge = errors.New("text is larger than 1 MiB")

// Open connects to the clipboard. The backend is "wayland", "x11" or "auto".
// "auto" tries Wayland first and then X11.
func Open(backend string) (Clipboard, error) {
	switch backend {
	case "wayland":
		return openWayland()
	case "x11":
		return openX11()
	case "auto":
		w, werr := openWayland()
		if werr == nil {
			return w, nil
		}
		x, xerr := openX11()
		if xerr == nil {
			return x, nil
		}
		return nil, fmt.Errorf("no usable clipboard\n  wayland: %w\n  x11: %w", werr, xerr)
	}
	return nil, fmt.Errorf("unknown backend %q", backend)
}

func newChange(types []string) Change {
	return Change{Types: types, Own: slices.Contains(types, Marker)}
}

// textType returns the best plain text format in types, or "".
func textType(types []string) string {
	for _, t := range textTypes {
		if slices.Contains(types, t) {
			return t
		}
	}
	return ""
}
