package clip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")

	procAddClipboardFormatListener = user32.NewProc("AddClipboardFormatListener")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procCreateWindowEx             = user32.NewProc("CreateWindowExW")
	procDefWindowProc              = user32.NewProc("DefWindowProcW")
	procDispatchMessage            = user32.NewProc("DispatchMessageW")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procEnumClipboardFormats       = user32.NewProc("EnumClipboardFormats")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procGetClipboardFormatName     = user32.NewProc("GetClipboardFormatNameW")
	procGetClipboardOwner          = user32.NewProc("GetClipboardOwner")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procGetMessage                 = user32.NewProc("GetMessageW")
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procPostMessage                = user32.NewProc("PostMessageW")
	procRegisterClassEx            = user32.NewProc("RegisterClassExW")
	procRegisterClipboardFormat    = user32.NewProc("RegisterClipboardFormatW")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procSetTimer                   = user32.NewProc("SetTimer")
	procKillTimer                  = user32.NewProc("KillTimer")
	procGetDC                      = user32.NewProc("GetDC")
	procReleaseDC                  = user32.NewProc("ReleaseDC")
	procCreateDIBitmap             = gdi32.NewProc("CreateDIBitmap")
	procDeleteObject               = gdi32.NewProc("DeleteObject")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
)

const (
	cfBitmap      = 2
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15 // copied files
	cfDIBV5       = 17

	wmRenderFormat     = 0x0305
	wmRenderAllFormats = 0x0306
	wmDestroyClipboard = 0x0307
	wmClipboardUpdate  = 0x031D
	wmTimer            = 0x0113
	wmCall             = 0x8001 // WM_APP + 1: run the functions in calls

	hwndMessage  = ^uintptr(2) // HWND_MESSAGE, a window that only gets messages
	gmemMoveable = 0x0002

	// settleTime is the wait between a change and reading it. Applications can
	// open the clipboard several times for one copy, and some fail if another
	// program has it open in between.
	settleTime = 100 * time.Millisecond

	openAttempts  = 20
	openRetryTime = 25 * time.Millisecond
)

// standardFormats names the formats without a registered name.
var standardFormats = map[uint32]string{
	1: "CF_TEXT", cfBitmap: "CF_BITMAP", 7: "CF_OEMTEXT", cfDIB: "CF_DIB",
	cfUnicodeText: "CF_UNICODETEXT", cfHDrop: "CF_HDROP", 16: "CF_LOCALE", cfDIBV5: "CF_DIBV5",
}

// win is the Windows clipboard. All clipboard calls run on one thread, which
// owns the window.
type win struct {
	hwnd    uintptr
	changes chan Change
	calls   chan func()
	done    chan struct{}
	err     error // set before changes is closed

	marker, noCloud, history uint32
	html, rtf, png           uint32

	offer  *Offer // content we offer, nil if none
	ownSeq uint32 // clipboard number after our last change
}

// Open connects to the clipboard. Windows has one backend, "auto".
func Open(backend string) (Clipboard, error) {
	if backend != "auto" {
		return nil, fmt.Errorf("unknown backend %q", backend)
	}
	w := &win{
		changes: make(chan Change, 16),
		calls:   make(chan func(), 16),
		done:    make(chan struct{}),
	}
	ready := make(chan error)
	go w.run(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return w, nil
}

func (w *win) Name() string           { return "Windows" }
func (w *win) Changes() <-chan Change { return w.changes }
func (w *win) Err() error             { return w.err }

func (w *win) Offer(o Offer) error {
	return w.call(func() error {
		return w.set(func() error {
			// No data: Windows asks for it with WM_RENDERFORMAT when an
			// application pastes.
			for _, f := range Formats {
				if slices.Contains(o.Formats, f) {
					for _, id := range w.formats(f) {
						setData(id, 0)
					}
				}
			}
			// Windows can also send its clipboard history to other devices
			// through Microsoft. Our content must stay on the LAN.
			if err := setBytes(w.noCloud, make([]byte, 4)); err != nil {
				return err
			}
			// The history of this computer would get all content at once.
			if o.Slow {
				if err := setBytes(w.history, make([]byte, 4)); err != nil {
					return err
				}
			}
			if err := setBytes(w.marker, []byte{1}); err != nil {
				return err
			}
			w.offer = &o
			return nil
		})
	})
}

// formats gives the Windows formats for a format.
func (w *win) formats(format string) []uint32 {
	switch format {
	case Text:
		return []uint32{cfUnicodeText}
	case HTML:
		return []uint32{w.html}
	case RTF:
		return []uint32{w.rtf}
	}
	// Windows can make one bitmap type from another, but it does not handle
	// transparency: a transparent background becomes black.
	return []uint32{w.png, cfDIB, cfBitmap, cfDIBV5}
}

func (w *win) Withdraw() error {
	return w.call(func() error {
		if w.offer == nil || !w.isOwner() {
			return nil
		}
		return w.set(func() error { return nil })
	})
}

func (w *win) isOwner() bool {
	owner, _, _ := procGetClipboardOwner.Call()
	return owner == w.hwnd
}

// set empties the clipboard and fills it with fill.
func (w *win) set(fill func() error) error {
	if err := w.open(); err != nil {
		return err
	}
	// EmptyClipboard sends WM_DESTROYCLIPBOARD to the old owner, which can be
	// this window.
	procEmptyClipboard.Call()
	err := fill()
	procCloseClipboard.Call()
	n, _, _ := procGetClipboardSequenceNumber.Call()
	w.ownSeq = uint32(n)
	return err
}

// open waits for other applications that have the clipboard open.
func (w *win) open() error {
	var err error
	for range openAttempts {
		var ok uintptr
		if ok, _, err = procOpenClipboard.Call(w.hwnd); ok != 0 {
			return nil
		}
		time.Sleep(openRetryTime)
	}
	return fmt.Errorf("another application keeps the clipboard open: %w", err)
}

// call runs f on the window thread and waits for it.
func (w *win) call(f func() error) error {
	result := make(chan error, 1)
	select {
	case w.calls <- func() { result <- f() }:
	case <-w.done:
		return w.err
	}
	procPostMessage.Call(w.hwnd, wmCall, 0, 0)
	select {
	case err := <-result:
		return err
	case <-w.done:
		return w.err
	}
}

type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

type msg struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	x, y           int32
	private        uint32
}

func (w *win) run(ready chan<- error) {
	runtime.LockOSThread() // never unlocked: the thread ends with the window
	if err := w.setup(); err != nil {
		ready <- err
		return
	}
	ready <- nil
	var m msg
	for {
		r, _, err := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			w.err = fmt.Errorf("the clipboard window was closed: %w", err)
			close(w.done)
			close(w.changes)
			return
		}
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (w *win) setup() error {
	for name, id := range map[string]*uint32{
		Marker: &w.marker, "CanUploadToCloudClipboard": &w.noCloud, "CanIncludeInClipboardHistory": &w.history,
		"HTML Format": &w.html, "Rich Text Format": &w.rtf, "PNG": &w.png,
	} {
		var err error
		if *id, err = registerFormat(name); err != nil {
			return err
		}
	}
	var instance windows.Handle
	if err := windows.GetModuleHandleEx(0, nil, &instance); err != nil {
		return err
	}
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf("SeamlessClipboard%p", w))
	class := wndClassEx{
		wndProc:   syscall.NewCallback(w.wndProc),
		instance:  uintptr(instance),
		className: name,
	}
	class.size = uint32(unsafe.Sizeof(class))
	if r, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&class))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %w", err)
	}
	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0,
		hwndMessage, 0, uintptr(instance), 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	w.hwnd = hwnd
	if r, _, err := procAddClipboardFormatListener.Call(hwnd); r == 0 {
		return fmt.Errorf("AddClipboardFormatListener: %w", err)
	}
	return nil
}

func (w *win) wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	switch message {
	case wmCall:
		for {
			select {
			case f := <-w.calls:
				f()
			default:
				return 0
			}
		}
	case wmClipboardUpdate:
		procSetTimer.Call(hwnd, 1, uintptr(settleTime.Milliseconds()), 0) // restarts it
		return 0
	case wmTimer:
		procKillTimer.Call(hwnd, 1)
		w.changed()
		return 0
	case wmRenderFormat:
		// An application pastes, and has the clipboard open. It waits here.
		w.render(uint32(wParam))
		return 0
	case wmDestroyClipboard:
		w.offer = nil
		return 0
	case wmRenderAllFormats:
		return 0 // the program ends; content we do not have is lost
	}
	r, _, _ := procDefWindowProc.Call(hwnd, message, wParam, lParam)
	return r
}

// render gives one format to the application that pastes. It gets nothing if
// there is an error.
func (w *win) render(id uint32) {
	if w.offer == nil {
		return
	}
	for _, f := range w.offer.Formats {
		if !slices.Contains(w.formats(f), id) {
			continue
		}
		var b bytes.Buffer
		if w.offer.Read(f, &b) != nil {
			return
		}
		data := b.Bytes()
		switch id {
		case cfUnicodeText:
			data = toUTF16(b.String())
		case w.html:
			data = append(toWindowsHTML(data), 0)
		case w.rtf:
			data = append(data, 0)
		case cfDIB, cfBitmap, cfDIBV5:
			img, err := decodeImage(data)
			if err != nil {
				return
			}
			data = encodeDIB(img, id == cfDIBV5)
			if id == cfBitmap {
				setBitmap(data)
				return
			}
		}
		setBytes(id, data)
		return
	}
}

func (w *win) changed() {
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	if uint32(seq) == w.ownSeq || w.offer != nil && w.isOwner() {
		w.changes <- Change{Own: true}
		return
	}
	if err := w.open(); err != nil {
		w.changes <- Change{Err: err}
		return
	}
	c, convert := w.readChange()
	procCloseClipboard.Call()
	// This can take a while. Other applications must not wait for it.
	convert()
	w.changes <- *c
}

// readChange reads the clipboard, which must be open. The function that it
// returns changes the content to our formats.
func (w *win) readChange() (*Change, func()) {
	var ids []uint32
	var types []string
	for f := uintptr(0); ; {
		f, _, _ = procEnumClipboardFormats.Call(f)
		if f == 0 {
			break
		}
		ids = append(ids, uint32(f))
		types = append(types, formatName(uint32(f)))
	}
	c := newChange(types)
	if c.Own || slices.Contains(ids, cfHDrop) {
		return &c, func() {}
	}
	type content struct {
		format string
		data   []byte
		err    error
		change func([]byte) ([]byte, error)
	}
	var all []content
	read := func(format string, id uint32, change func([]byte) ([]byte, error)) {
		if slices.Contains(ids, id) {
			data, err := getBytes(id)
			all = append(all, content{format, data, err, change})
		}
	}
	read(Text, cfUnicodeText, fromUTF16)
	read(HTML, w.html, fromWindowsHTML)
	read(RTF, w.rtf, func(b []byte) ([]byte, error) { return bytes.TrimRight(b, "\x00"), nil })
	if slices.Contains(ids, w.png) {
		read(PNG, w.png, func(b []byte) ([]byte, error) { return b, nil })
	} else if i := slices.IndexFunc(ids, func(id uint32) bool { return id == cfDIB || id == cfDIBV5 }); i >= 0 {
		// The first one is from the application. Windows makes the other.
		read(PNG, ids[i], func(b []byte) ([]byte, error) {
			img, err := decodeDIB(b, -1)
			if err != nil {
				return nil, err
			}
			return encodePNG(img)
		})
	}
	return &c, func() {
		for _, p := range all {
			if p.err == nil {
				p.data, p.err = p.change(p.data)
			}
			c.add(p.format, p.data, p.err)
		}
	}
}

func formatName(f uint32) string {
	if n, ok := standardFormats[f]; ok {
		return n
	}
	buf := make([]uint16, 256)
	n, _, _ := procGetClipboardFormatName.Call(uintptr(f), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return fmt.Sprintf("format %d", f)
	}
	return windows.UTF16ToString(buf[:n])
}

func registerFormat(name string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	f, _, err := procRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
	if f == 0 {
		return 0, fmt.Errorf("RegisterClipboardFormat: %w", err)
	}
	return uint32(f), nil
}

func getBytes(id uint32) ([]byte, error) {
	h, _, err := procGetClipboardData.Call(uintptr(id))
	if h == 0 {
		return nil, fmt.Errorf("GetClipboardData: %w", err)
	}
	size, _, _ := procGlobalSize.Call(h)
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		return nil, fmt.Errorf("GlobalLock: %w", err)
	}
	defer procGlobalUnlock.Call(h)
	return bytes.Clone(unsafe.Slice((*byte)(pointer(p)), size)), nil
}

func fromUTF16(b []byte) ([]byte, error) {
	units := make([]uint16, 0, len(b)/2)
	for ; len(b) >= 2; b = b[2:] {
		u := binary.LittleEndian.Uint16(b)
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	return normalize([]byte(string(utf16.Decode(units)))), nil
}

func toUTF16(text string) []byte {
	// Many Windows applications need \r\n line ends.
	units := utf16.Encode([]rune(strings.ReplaceAll(text, "\n", "\r\n")))
	b := make([]byte, 0, 2*len(units)+2)
	for _, u := range units {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return append(b, 0, 0)
}

func setBytes(format uint32, b []byte) error {
	h, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(b)))
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	copy(unsafe.Slice((*byte)(pointer(p)), len(b)), b)
	procGlobalUnlock.Call(h)
	if !setData(format, h) {
		procGlobalFree.Call(h)
		return errors.New("SetClipboardData failed")
	}
	return nil // Windows owns the memory now
}

// setBitmap gives a bitmap of the old type as a graphics object.
func setBitmap(dib []byte) {
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	const cbmInit = 4 // use the pixels
	h, _, _ := procCreateDIBitmap.Call(screen, uintptr(unsafe.Pointer(&dib[0])), cbmInit,
		uintptr(unsafe.Pointer(&dib[infoHeader])), uintptr(unsafe.Pointer(&dib[0])), 0)
	if h != 0 && !setData(cfBitmap, h) {
		procDeleteObject.Call(h)
	}
}

func setData(format uint32, h uintptr) bool {
	r, _, _ := procSetClipboardData.Call(uintptr(format), h)
	return r != 0
}

// pointer converts an address from Windows. The memory is not Go memory, so
// the garbage collector cannot move it.
func pointer(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
