package clip

import (
	"fmt"
	"slices"
)

// targets are the names of each format on Linux, best first.
var targets = map[string][]string{
	Text: {"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"},
	HTML: {"text/html"},
	RTF:  {"text/rtf", "application/rtf"},
	PNG:  {"image/png"},
}

// otherImages are changed to PNG if an application has no PNG.
var otherImages = []string{"image/bmp", "image/x-bmp", "image/jpeg", "image/gif"}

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

// offerTypes gives the types to offer for some formats.
func offerTypes(formats []string) []string {
	var types []string
	for _, f := range formats {
		types = append(types, targets[f]...)
	}
	return types
}

// formatOf gives the format for an offered type.
func formatOf(typ string) string {
	for f, types := range targets {
		if slices.Contains(types, typ) {
			return f
		}
	}
	return Text // STRING and TEXT, for old applications
}

// part is one format to read from an application.
type part struct{ format, typ string }

// partsOf tells what to read. File managers also offer the paths of copied
// files as text. That is not a text copy.
func partsOf(types []string) []part {
	var parts []part
	files := slices.Contains(types, "text/uri-list")
	for _, f := range Formats {
		names := targets[f]
		if f == PNG {
			names = slices.Concat(names, otherImages)
		} else if files {
			continue
		}
		for _, t := range names {
			if slices.Contains(types, t) {
				parts = append(parts, part{f, t})
				break
			}
		}
	}
	return parts
}

// convert changes what an application gave to what goes to other computers.
func (p part) convert(b []byte) ([]byte, error) {
	switch {
	case p.format == Text:
		return normalize(b), nil
	case p.format == HTML:
		return normalizeHTML(b), nil
	case p.format == PNG && p.typ != PNG && len(b) > 0:
		return toPNG(b)
	}
	return b, nil
}
