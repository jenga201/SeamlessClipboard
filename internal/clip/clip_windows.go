package clip

import (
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
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15 // copied files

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
	1: "CF_TEXT", 2: "CF_BITMAP", 7: "CF_OEMTEXT", 8: "CF_DIB",
	cfUnicodeText: "CF_UNICODETEXT", cfHDrop: "CF_HDROP", 16: "CF_LOCALE", 17: "CF_DIBV5",
}

// win is the Windows clipboard. All clipboard calls run on one thread, which
// owns the window.
type win struct {
	hwnd    uintptr
	changes chan Change
	calls   chan func()
	done    chan struct{}
	err     error // set before changes is closed

	marker  uint32
	noCloud uint32
	read    ReadFunc // content we offer, nil if none
	ownSeq  uint32   // clipboard number after our last change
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

func (w *win) Offer(read ReadFunc) error {
	return w.call(func() error {
		return w.set(func() error {
			// No data: Windows asks for it with WM_RENDERFORMAT when an
			// application pastes.
			setData(cfUnicodeText, 0)
			// Windows can also send its clipboard history to other devices
			// through Microsoft. Our content must stay on the LAN.
			if err := setBytes(w.noCloud, make([]byte, 4)); err != nil {
				return err
			}
			if err := setBytes(w.marker, []byte{1}); err != nil {
				return err
			}
			w.read = read
			return nil
		})
	})
}

func (w *win) Withdraw() error {
	return w.call(func() error {
		if w.read == nil || !w.isOwner() {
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
	var err error
	if w.marker, err = registerFormat(Marker); err != nil {
		return err
	}
	if w.noCloud, err = registerFormat("CanUploadToCloudClipboard"); err != nil {
		return err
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
		w.read = nil
		return 0
	case wmRenderAllFormats:
		return 0 // the program ends; content we do not have is lost
	}
	r, _, _ := procDefWindowProc.Call(hwnd, message, wParam, lParam)
	return r
}

func (w *win) render(format uint32) {
	if w.read == nil || format != cfUnicodeText {
		return
	}
	text, err := w.read()
	if err != nil {
		return // the application gets an empty paste
	}
	setText(text)
}

func (w *win) changed() {
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	if uint32(seq) == w.ownSeq || w.read != nil && w.isOwner() {
		w.changes <- Change{Own: true}
		return
	}
	if err := w.open(); err != nil {
		w.changes <- Change{Err: err}
		return
	}
	c := readChange()
	procCloseClipboard.Call()
	w.changes <- c
}

// readChange reads the clipboard, which must be open.
func readChange() Change {
	var types []string
	var hasText, hasFiles bool
	for f := uintptr(0); ; {
		f, _, _ = procEnumClipboardFormats.Call(f)
		if f == 0 {
			break
		}
		types = append(types, formatName(uint32(f)))
		hasText = hasText || f == cfUnicodeText
		hasFiles = hasFiles || f == cfHDrop
	}
	c := newChange(types)
	// Applications that clear the clipboard through OLE leave these two.
	c.Cleared = !slices.ContainsFunc(types, func(t string) bool {
		return t != "DataObject" && t != "Ole Private Data"
	})
	if c.Own || !hasText || hasFiles {
		return c
	}
	text, err := getText()
	if err != nil {
		c.Err = err
		return c
	}
	c.Text, c.HasText = text, true
	return c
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

func getText() (string, error) {
	h, _, err := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", fmt.Errorf("GetClipboardData: %w", err)
	}
	size, _, _ := procGlobalSize.Call(h)
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		return "", fmt.Errorf("GlobalLock: %w", err)
	}
	defer procGlobalUnlock.Call(h)
	units := unsafe.Slice((*uint16)(pointer(p)), size/2)
	for i, u := range units {
		if u == 0 {
			units = units[:i]
			break
		}
	}
	return normalize([]byte(string(utf16.Decode(units)))), nil
}

func setText(text string) error {
	// Many Windows applications need \r\n line ends.
	units := utf16.Encode([]rune(strings.ReplaceAll(text, "\n", "\r\n")))
	b := make([]byte, 0, 2*len(units)+2)
	for _, u := range units {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return setBytes(cfUnicodeText, append(b, 0, 0))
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

func setData(format uint32, h uintptr) bool {
	r, _, _ := procSetClipboardData.Call(uintptr(format), h)
	return r != 0
}

// pointer converts an address from Windows. The memory is not Go memory, so
// the garbage collector cannot move it.
func pointer(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
