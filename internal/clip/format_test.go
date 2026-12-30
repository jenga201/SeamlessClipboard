package clip

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestNormalizeHTML(t *testing.T) {
	for in, want := range map[string]string{
		"<b>é</b>\x00": htmlCharset + "<b>é</b>",
		`<meta http-equiv="content-type" content="text/html; charset=utf-8">x`: `<meta http-equiv="content-type" content="text/html; charset=utf-8">x`,
		"<html><HEAD lang=x><title>": "<html><HEAD lang=x>" + htmlCharset + "<title>",
		"\xFF\xFE<\x00b\x00>\x00":    htmlCharset + "<b>",
		"":                           "",
	} {
		if got := string(normalizeHTML([]byte(in))); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestWindowsHTML(t *testing.T) {
	for _, in := range []string{
		"<b>é</b>", "<html><head><style>p{}</style></head><body class=x>\n<p>é</p></body></html>",
		"<html><body>a<!--StartFragment-->é<!--EndFragment-->b</body></html>", "<!--StartFragment-->half", "<header>x</header>",
	} {
		b := toWindowsHTML(normalizeHTML([]byte(in)))
		var version string
		var n [4]int
		for i, line := range strings.SplitN(string(b), "\r\n", 6)[:5] {
			_, v, _ := strings.Cut(line, ":")
			if i == 0 {
				version = v
				continue
			}
			for _, c := range v {
				n[i-1] = 10*n[i-1] + int(c-'0')
			}
		}
		if version != "0.9" || n[1] != len(b) || !bytes.HasPrefix(b[n[0]:], []byte("<")) {
			t.Errorf("%q: wrong header: %q", in, b)
		}
		if !bytes.HasSuffix(b[:n[2]], []byte(fragmentStart)) || !bytes.HasPrefix(b[n[3]:], []byte(fragmentEnd)) {
			t.Errorf("%q: wrong fragment: %q", in, b)
		}
		back, err := fromWindowsHTML(append(b, 0))
		if err != nil || !bytes.Equal(back, b[n[0]:]) {
			t.Errorf("%q came back as %q, %v", in, back, err)
		}
	}
	if _, err := fromWindowsHTML([]byte("StartHTML:-1\nEndHTML:99999\nno")); err == nil {
		t.Error("wrong HTML Format was accepted")
	}
}

func testImage(width, height int, transparent bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7 / 3)
		if i%4 == 3 && !transparent {
			img.Pix[i] = 255
		}
	}
	return img
}

func TestBitmapRoundTrip(t *testing.T) {
	for _, transparent := range []bool{false, true} {
		img := testImage(31, 17, transparent)
		file, err := encodePNG(img)
		if err != nil {
			t.Fatal(err)
		}
		in, err := decodeImage(file)
		if err != nil {
			t.Fatal(err)
		}
		out, err := decodeDIB(encodeDIB(in, true), -1)
		if err != nil || !bytes.Equal(out.Pix, img.Pix) {
			t.Errorf("transparent %v: pixels changed, %v", transparent, err)
		}
		// The old type has no transparency.
		out, err = decodeDIB(encodeDIB(in, false), -1)
		if err != nil || !out.Opaque() || !transparent && !bytes.Equal(out.Pix, img.Pix) {
			t.Errorf("transparent %v: wrong old bitmap, %v", transparent, err)
		}
	}
	white, _ := decodeDIB(encodeDIB(image.NewNRGBA(image.Rect(0, 0, 1, 1)), false), -1)
	if got := white.NRGBAAt(0, 0); got != (color.NRGBA{255, 255, 255, 255}) {
		t.Errorf("the background is %v", got)
	}
}

// bitmap makes a bitmap of 2 x 2 pixels.
func bitmap(depth uint16, compression uint32, height int32, rest ...byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, infoHeader)
	b = binary.LittleEndian.AppendUint32(b, 2)
	b = binary.LittleEndian.AppendUint32(b, uint32(height))
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, depth)
	b = binary.LittleEndian.AppendUint32(b, compression)
	return append(append(b, make([]byte, infoHeader-len(b))...), rest...)
}

func TestBitmapTypes(t *testing.T) {
	red, blue := color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}
	palette2 := []byte{0, 0, 255, 0, 255, 0, 0, 0} // red, blue
	// Red is at the top left and the bottom right.
	for name, b := range map[string][]byte{
		"1 bit":              bitmap(1, 0, 2, append(palette2, 0b10000000, 0, 0, 0, 0b01000000, 0, 0, 0)...),
		"4 bits":             bitmap(4, 0, 2, append(append(palette2, make([]byte, 14*4)...), 0x10, 0, 0, 0, 0x01, 0, 0, 0)...),
		"16 bits":            bitmap(16, 0, 2, 0x1F, 0, 0, 0x7C, 0, 0x7C, 0x1F, 0),
		"24 bits, top first": bitmap(24, 0, -2, 0, 0, 255, 255, 0, 0, 0, 0, 255, 0, 0, 0, 0, 255, 0, 0),
		"32 bits":            bitmap(32, 0, 2, 255, 0, 0, 0, 0, 0, 255, 0, 0, 0, 255, 0, 255, 0, 0, 0),
		"32 bits, masks": bitmap(32, 3, 2, 255, 0, 0, 0, 0, 255, 0, 0, 0, 0, 255, 0,
			0, 0, 255, 0, 255, 0, 0, 0, 255, 0, 0, 0, 0, 0, 255, 0),
	} {
		img, err := decodeDIB(b, -1)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for i, want := range []color.NRGBA{red, blue, blue, red} {
			if got := img.NRGBAAt(i%2, i/2); got != want {
				t.Errorf("%s: pixel %d is %v, want %v", name, i, got, want)
			}
		}
	}
	for name, b := range map[string][]byte{
		"empty": nil, "no pixels": bitmap(32, 0, 2), "half": bitmap(32, 0, 2, 1, 2, 3, 4), "compressed": bitmap(8, 1, 2, 0),
		"depth": bitmap(7, 0, 2, 0), "no height": bitmap(32, 0, 0), "huge": bitmap(32, 0, 1<<30), "lowest": bitmap(32, 0, -1<<31),
	} {
		if _, err := decodeDIB(b, -1); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOtherImages(t *testing.T) {
	img := testImage(8, 8, false)
	file := append([]byte("BM"), 0, 0, 0, 0, 0, 0, 0, 0, 14+infoHeader, 0, 0, 0)
	got, err := toPNG(append(file, encodeDIB(img, false)...))
	want, _ := encodePNG(img)
	if err != nil || !SameImage(got, want) {
		t.Errorf("BMP file: %v", err)
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	if got, err := toPNG(b.Bytes()); err != nil || !bytes.HasPrefix(got, []byte("\x89PNG")) {
		t.Errorf("JPEG file: %v", err)
	}
	if SameImage(want, []byte("x")) || SameImage(want, func() []byte { p, _ := encodePNG(testImage(8, 8, true)); return p }()) {
		t.Error("other images are the same")
	}
}

func TestSpeed4K(t *testing.T) {
	img := testImage(3840, 2160, false)
	for i := range img.Pix { // a photo has a lot of noise
		if i%4 != 3 {
			img.Pix[i] = uint8(i/9000) + uint8(rand.Uint32()%32)
		}
	}
	start := time.Now()
	file, _ := encodePNG(img)
	encoded := time.Now()
	back, err := decodeImage(file)
	if err != nil {
		t.Fatal(err)
	}
	decoded := time.Now()
	encodeDIB(back, true)
	t.Logf("%d bytes, to PNG %v, from PNG %v, to bitmap %v", len(file), encoded.Sub(start), decoded.Sub(encoded), time.Since(decoded))
}
