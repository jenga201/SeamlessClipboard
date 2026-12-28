package clip

import (
	"fmt"
	"slices"
)

// textTypes are the plain text formats, best first.
var textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"}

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

// textType returns the best plain text format in types, or "". File managers
// also offer the paths of copied files as text. That is not a text copy.
func textType(types []string) string {
	if slices.Contains(types, "text/uri-list") {
		return ""
	}
	for _, t := range textTypes {
		if slices.Contains(types, t) {
			return t
		}
	}
	return ""
}
