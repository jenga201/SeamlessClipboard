package clip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// The formats that go between computers. Each system changes its own formats
// to and from these.
const (
	Text = "text/plain" // UTF-8 with \n line ends
	HTML = "text/html"  // UTF-8
	RTF  = "text/rtf"
	PNG  = "image/png"
)

// Formats are all formats, the simplest first.
var Formats = []string{Text, HTML, RTF, PNG}

// normalize makes text the same on all systems: valid UTF-8 with \n line ends,
// and without the ending zero that some applications add.
func normalize(b []byte) []byte {
	b = bytes.TrimRight(bytes.ToValidUTF8(b, []byte("\uFFFD")), "\x00")
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

const htmlCharset = `<meta charset="utf-8">`

// normalizeHTML gives UTF-8 that also says so. Without that, some applications
// expect another character set.
func normalizeHTML(b []byte) []byte {
	for bom, order := range map[string]binary.ByteOrder{"\xFF\xFE": binary.LittleEndian, "\xFE\xFF": binary.BigEndian} {
		if bytes.HasPrefix(b, []byte(bom)) {
			var units []uint16
			for b = b[2:]; len(b) >= 2; b = b[2:] {
				units = append(units, order.Uint16(b))
			}
			b = []byte(string(utf16.Decode(units)))
			break
		}
	}
	b = bytes.TrimPrefix(b, []byte("\uFEFF"))
	b = bytes.TrimRight(bytes.ToValidUTF8(b, []byte("\uFFFD")), "\x00")
	if len(b) == 0 || bytes.Contains(bytes.ToLower(b[:min(len(b), 1024)]), []byte("charset")) {
		return b
	}
	// It goes in the head, if there is one: a tag before <html> is wrong.
	at := 0
	for _, tag := range []string{"<html", "<head"} {
		if _, end := findTag(b, tag); end > 0 {
			at = end
		}
	}
	return slices.Concat(b[:at], []byte(htmlCharset), b[at:])
}

// findTag finds the first tag that starts with name, such as "<body". It
// gives -1 if there is none.
func findTag(b []byte, name string) (start, end int) {
	lower := bytes.ToLower(b)
	for from := 0; ; {
		i := bytes.Index(lower[from:], []byte(name))
		if i < 0 {
			return -1, -1
		}
		start = from + i
		from = start + len(name)
		if from < len(b) && (b[from] == '>' || b[from] == ' ' || b[from] == '\n' || b[from] == '\r' || b[from] == '\t') {
			if i := bytes.IndexByte(b[from:], '>'); i >= 0 {
				return start, from + i + 1
			}
		}
	}
}

const (
	fragmentStart = "<!--StartFragment-->"
	fragmentEnd   = "<!--EndFragment-->"
)

// fromWindowsHTML takes the document out of the "HTML Format" of Windows. The
// whole document is used, not only the copied fragment, because the styles can
// be outside the fragment.
func fromWindowsHTML(b []byte) ([]byte, error) {
	b = bytes.TrimRight(b, "\x00")
	field := func(name string) int {
		_, rest, ok := bytes.Cut(b[:min(len(b), 512)], []byte(name+":"))
		if !ok {
			return -1
		}
		line, _, _ := bytes.Cut(rest, []byte("\n"))
		n, err := strconv.Atoi(strings.TrimSpace(string(line)))
		if err != nil {
			return -1
		}
		return n
	}
	for _, names := range [][2]string{{"StartHTML", "EndHTML"}, {"StartFragment", "EndFragment"}} {
		start, end := field(names[0]), min(field(names[1]), len(b))
		if start > 0 && end > start {
			return normalizeHTML(b[start:end]), nil
		}
	}
	return nil, errors.New("invalid HTML Format")
}

// toWindowsHTML makes the "HTML Format" of Windows, which needs the position of
// the document and of the copied fragment.
func toWindowsHTML(b []byte) []byte {
	if !bytes.Contains(b, []byte(fragmentStart)) || !bytes.Contains(b, []byte(fragmentEnd)) {
		b = bytes.ReplaceAll(b, []byte(fragmentStart), nil)
		b = bytes.ReplaceAll(b, []byte(fragmentEnd), nil)
		if _, body := findTag(b, "<body"); body >= 0 {
			end := bytes.LastIndex(bytes.ToLower(b), []byte("</body"))
			if end < body {
				end = len(b)
			}
			b = slices.Concat(b[:body], []byte(fragmentStart), b[body:end], []byte(fragmentEnd), b[end:])
		} else {
			b = slices.Concat([]byte("<html><body>"+fragmentStart), b, []byte(fragmentEnd+"</body></html>"))
		}
	}
	const header = "Version:0.9\r\nStartHTML:%010d\r\nEndHTML:%010d\r\nStartFragment:%010d\r\nEndFragment:%010d\r\n"
	size := len(fmt.Sprintf(header, 0, 0, 0, 0))
	return append(fmt.Appendf(nil, header, size, size+len(b),
		size+bytes.Index(b, []byte(fragmentStart))+len(fragmentStart),
		size+bytes.LastIndex(b, []byte(fragmentEnd))), b...)
}
