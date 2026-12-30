package clip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math/bits"
)

// maxPixels limits the memory for one image to 1 GB.
const maxPixels = 1 << 28

func checkSize(width, height int) error {
	if width <= 0 || height <= 0 || width > maxPixels/height {
		return fmt.Errorf("cannot use an image of %d x %d", width, height)
	}
	return nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var b bytes.Buffer
	// The local network is fast. A smaller file is not worth the wait.
	err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&b, img)
	return b.Bytes(), err
}

// toPNG changes an image file of another type.
func toPNG(b []byte) ([]byte, error) {
	if bytes.HasPrefix(b, []byte("BM")) && len(b) > 14 {
		img, err := decodeDIB(b[14:], int(binary.LittleEndian.Uint32(b[10:]))-14)
		if err != nil {
			return nil, err
		}
		return encodePNG(img)
	}
	img, err := decodeImage(b)
	if err != nil {
		return nil, err
	}
	return encodePNG(img)
}

func decodeImage(b []byte) (*image.NRGBA, error) {
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if err := checkSize(c.Width, c.Height); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	switch img := img.(type) {
	case *image.NRGBA:
		return img, nil
	case *image.RGBA:
		if img.Opaque() { // the same bytes
			return &image.NRGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect}, nil
		}
	}
	out := image.NewNRGBA(img.Bounds())
	draw.Draw(out, out.Rect, img, out.Rect.Min, draw.Src)
	return out, nil
}

// SameImage tells if two PNG files have the same pixels.
func SameImage(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	ca, erra := png.DecodeConfig(bytes.NewReader(a))
	cb, errb := png.DecodeConfig(bytes.NewReader(b))
	if erra != nil || errb != nil || ca.Width != cb.Width || ca.Height != cb.Height {
		return false
	}
	x, erra := decodeImage(a)
	y, errb := decodeImage(b)
	return erra == nil && errb == nil && bytes.Equal(x.Pix, y.Pix)
}

const (
	biRGB       = 0
	biBitfields = 3

	infoHeader = 40
	v5Header   = 124
)

// decodeDIB reads a Windows bitmap without its file header. The pixels start
// at offset, or after the header and the colors if offset is negative.
func decodeDIB(b []byte, offset int) (*image.NRGBA, error) {
	if len(b) < infoHeader {
		return nil, errors.New("the bitmap has no header")
	}
	u32 := func(at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }
	header := int(u32(0))
	width, height := int(int32(u32(4))), int(int32(u32(8)))
	depth, compression, colors := int(binary.LittleEndian.Uint16(b[14:])), u32(16), int(u32(32))
	if header < infoHeader || header > len(b) {
		return nil, errors.New("the bitmap has an unknown header")
	}
	topDown := height < 0
	if topDown {
		height = -height
	}
	if err := checkSize(width, height); err != nil {
		return nil, err
	}

	var masks [4]uint32 // red, green, blue, alpha
	switch {
	case compression == biBitfields && (depth == 16 || depth == 32):
		if header == infoHeader {
			header += 12
		}
		if len(b) < header {
			return nil, errors.New("the bitmap has no color masks")
		}
		masks = [4]uint32{u32(40), u32(44), u32(48), 0}
	case compression != biRGB:
		return nil, fmt.Errorf("the bitmap has compression %d", compression)
	case depth == 16:
		masks = [4]uint32{0x7C00, 0x3E0, 0x1F, 0}
	case depth == 24 || depth == 32:
		masks = [4]uint32{0xFF0000, 0xFF00, 0xFF, 0}
	case depth != 1 && depth != 4 && depth != 8:
		return nil, fmt.Errorf("the bitmap has %d bits per pixel", depth)
	}
	if depth == 32 && header >= 56 {
		masks[3] = u32(52)
	}

	if depth <= 8 && (colors <= 0 || colors > 1<<depth) {
		colors = 1 << depth
	}
	palette := b[header:]
	if offset < 0 {
		offset = header + 4*colors
	}
	stride := (width*depth + 31) / 32 * 4
	if offset < header || offset > len(b) || stride > (len(b)-offset)/height {
		return nil, errors.New("the bitmap is not complete")
	}
	pixels := b[offset:]
	if depth <= 8 && len(palette) < 4*colors {
		return nil, errors.New("the bitmap has no colors")
	}

	var channel [4]struct {
		mask  uint32
		shift int
		max   uint32
	}
	for i, m := range masks {
		channel[i].mask = m
		channel[i].shift = bits.TrailingZeros32(m) & 31
		channel[i].max = m >> channel[i].shift
	}
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	var anyAlpha uint8
	for y := range height {
		from := height - 1 - y
		if topDown {
			from = y
		}
		row, out := pixels[from*stride:][:stride], img.Pix[y*img.Stride:][:4*width]
		for x := range width {
			p := out[4*x:][:4]
			var v uint32
			switch depth {
			case 32:
				v = binary.LittleEndian.Uint32(row[4*x:])
			case 24:
				v = uint32(row[3*x]) | uint32(row[3*x+1])<<8 | uint32(row[3*x+2])<<16
			case 16:
				v = uint32(binary.LittleEndian.Uint16(row[2*x:]))
			default:
				i := int(row[x*depth/8]>>(8-depth-x*depth%8)) & (1<<depth - 1)
				if i < colors {
					p[0], p[1], p[2] = palette[4*i+2], palette[4*i+1], palette[4*i]
				}
				continue
			}
			for i := range channel {
				c := &channel[i]
				switch c.max {
				case 0:
				case 255:
					p[i] = uint8(v >> c.shift)
				default:
					p[i] = uint8(uint64(v&c.mask>>c.shift) * 255 / uint64(c.max))
				}
			}
			anyAlpha |= p[3]
		}
	}
	// Some applications say that there is transparency, but leave it at zero.
	if anyAlpha == 0 {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return img, nil
}

// encodeDIB makes a Windows bitmap without a file header. The new header type
// has transparency. The old one gets a white background.
func encodeDIB(img *image.NRGBA, transparent bool) []byte {
	width, height := img.Rect.Dx(), img.Rect.Dy()
	header := infoHeader
	if transparent {
		header = v5Header
	}
	b := make([]byte, header+4*width*height)
	put := func(at int, v uint32) { binary.LittleEndian.PutUint32(b[at:], v) }
	put(0, uint32(header))
	put(4, uint32(width))
	put(8, uint32(height))
	put(12, 1|32<<16) // planes, bits per pixel
	put(20, uint32(4*width*height))
	if transparent {
		put(16, biBitfields)
		put(40, 0xFF0000)
		put(44, 0xFF00)
		put(48, 0xFF)
		put(52, 0xFF000000)
		put(56, 0x73524742) // sRGB
		put(108, 4)         // for images
	}
	for y := range height {
		in := img.Pix[y*img.Stride:][:4*width]
		out := b[header+4*width*(height-1-y):][:4*width]
		for i := 0; i < len(in); i += 4 {
			r, g, b, a := in[i], in[i+1], in[i+2], in[i+3]
			if !transparent && a != 255 {
				white := 255 * (255 - uint32(a))
				r = uint8((uint32(r)*uint32(a) + white + 127) / 255)
				g = uint8((uint32(g)*uint32(a) + white + 127) / 255)
				b = uint8((uint32(b)*uint32(a) + white + 127) / 255)
				a = 255
			}
			out[i], out[i+1], out[i+2], out[i+3] = b, g, r, a
		}
	}
	return b
}
