package clip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// A minimal Wayland client: only the messages the data-control protocol needs.
// ext-data-control-v1 and wlr-data-control-unstable-v1 number their messages
// the same way, so one implementation serves both.

const (
	displayID  = 1
	registryID = 2

	// Requests.
	displaySync         = 0
	displayGetRegistry  = 1
	registryBind        = 0
	managerCreateSource = 0
	managerGetDevice    = 1
	deviceSetSelection  = 0
	sourceOffer         = 0
	sourceDestroy       = 1
	offerReceive        = 0
	offerDestroy        = 1

	// Events.
	displayError    = 0
	registryGlobal  = 0
	deviceDataOffer = 0
	deviceSelection = 1
	deviceFinished  = 2
	devicePrimary   = 3
	sourceSend      = 0
	sourceCancelled = 1
	offerOffer      = 0
)

type wayland struct {
	conn *net.UnixConn
	name string

	buf []byte // received bytes that are not parsed yet
	fds []int  // received file descriptors that are not used yet

	changes chan Change
	err     error // set before changes is closed

	device uint32
	skip   bool                // do not report the clipboard content
	offers map[uint32][]string // formats per offer; read loop only

	mu      sync.Mutex // guards everything below, and writes to conn
	nextID  uint32
	manager uint32
	sources map[uint32]ReadFunc // content per live source
	current uint32              // the source on the clipboard, or 0
}

func openWayland() (Clipboard, error) {
	path := os.Getenv("WAYLAND_DISPLAY")
	if path == "" {
		return nil, errors.New("WAYLAND_DISPLAY is not set")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), path)
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	w := &wayland{
		conn:    conn,
		changes: make(chan Change, 16),
		offers:  map[uint32][]string{},
		nextID:  registryID + 1,
		sources: map[uint32]ReadFunc{},
	}
	if err := w.setup(); err != nil {
		conn.Close()
		return nil, err
	}
	go w.run()
	return w, nil
}

func (w *wayland) Name() string           { return "Wayland, " + w.name }
func (w *wayland) Changes() <-chan Change { return w.changes }
func (w *wayland) Err() error             { return w.err }

type global struct {
	name  uint32
	iface string
}

func (w *wayland) setup() error {
	globals := map[string]global{}
	w.send(displayID, displayGetRegistry, nil, uint32(registryID))
	err := w.roundTrip(func(obj uint32, op uint16, args *message) error {
		if obj == registryID && op == registryGlobal {
			g := global{name: args.uint(), iface: args.string()}
			if _, ok := globals[g.iface]; !ok {
				globals[g.iface] = g
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	seat, ok := globals["wl_seat"]
	if !ok {
		return errors.New("the compositor has no seat")
	}
	var manager global
	for _, iface := range []string{"ext_data_control_manager_v1", "zwlr_data_control_manager_v1"} {
		if g, ok := globals[iface]; ok {
			manager = g
			break
		}
	}
	if manager.iface == "" {
		return errors.New("the compositor has no data-control protocol (expected on GNOME)")
	}
	w.name = manager.iface
	seatID := w.newID()
	w.manager = w.newID()
	w.device = w.newID()
	w.bind(seat, seatID)
	w.bind(manager, w.manager)
	w.send(w.manager, managerGetDevice, nil, w.device, seatID)
	// The compositor first tells what is on the clipboard already. Skip it.
	w.skip = true
	err = w.roundTrip(w.handle)
	w.skip = false
	return err
}

// roundTrip handles events until the compositor has done all earlier requests.
func (w *wayland) roundTrip(handle func(uint32, uint16, *message) error) error {
	callback := w.newID()
	if err := w.send(displayID, displaySync, nil, callback); err != nil {
		return err
	}
	for {
		obj, op, args, err := w.next()
		if err != nil {
			return err
		}
		if obj == callback {
			return nil
		}
		if obj == displayID && op == displayError {
			return protocolError(args)
		}
		if err := handle(obj, op, args); err != nil {
			return err
		}
	}
}

// bind always asks for version 1, which has all that is needed here.
func (w *wayland) bind(g global, id uint32) {
	w.send(registryID, registryBind, nil, g.name, g.iface, uint32(1), id)
}

func (w *wayland) Offer(read ReadFunc) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	source := w.newID()
	w.sources[source] = read
	w.current = source
	w.send(w.manager, managerCreateSource, nil, source)
	for _, t := range append([]string{Marker, "STRING", "TEXT"}, textTypes...) {
		w.send(source, sourceOffer, nil, t)
	}
	return w.send(w.device, deviceSetSelection, nil, source)
}

func (w *wayland) Withdraw() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current == 0 {
		return nil
	}
	w.current = 0
	return w.send(w.device, deviceSetSelection, nil, uint32(0))
}

func (w *wayland) run() {
	defer close(w.changes)
	defer w.conn.Close()
	for {
		obj, op, args, err := w.next()
		if err != nil {
			w.err = err
			return
		}
		if err := w.handle(obj, op, args); err != nil {
			w.err = err
			return
		}
	}
}

func (w *wayland) handle(obj uint32, op uint16, args *message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if obj == displayID {
		if op == displayError {
			return protocolError(args)
		}
		return nil
	}
	if obj == w.device {
		switch op {
		case deviceDataOffer:
			w.offers[args.uint()] = nil
		case deviceSelection:
			offer := args.uint()
			switch {
			case offer == 0:
				// Cleared, or the application closed. Wayland does not tell
				// which, so this is not reported as cleared.
				if !w.skip {
					w.changes <- Change{}
				}
			case w.skip:
				w.dropOffer(offer)
			default:
				w.changed(offer)
			}
		case devicePrimary: // middle-click selection, not the clipboard
			if offer := args.uint(); offer != 0 {
				w.dropOffer(offer)
			}
		case deviceFinished:
			return errors.New("the compositor ended clipboard access")
		}
		return nil
	}
	if types, ok := w.offers[obj]; ok {
		if op == offerOffer {
			w.offers[obj] = append(types, args.string())
		}
		return nil
	}
	if read, ok := w.sources[obj]; ok {
		switch op {
		case sourceSend:
			args.string() // every offered format has the same content
			fd, err := w.takeFD()
			if err != nil {
				return err
			}
			go func() {
				f := os.NewFile(uintptr(fd), "paste")
				defer f.Close()
				// On an error the application gets an empty paste. The protocol
				// has no way to report a failure.
				if text, err := read(); err == nil {
					io.WriteString(f, text)
				}
			}()
		case sourceCancelled: // something else was copied
			w.send(obj, sourceDestroy, nil)
			delete(w.sources, obj)
			if w.current == obj {
				w.current = 0
			}
		}
	}
	return nil
}

// changed reads the text of the new clipboard content and reports it. The
// caller holds mu.
func (w *wayland) changed(offer uint32) {
	c := newChange(w.offers[offer])
	t := textType(c.Types)
	if c.Own || t == "" {
		w.dropOffer(offer)
		w.changes <- c
		return
	}
	r, wr, err := os.Pipe()
	if err != nil {
		w.dropOffer(offer)
		c.Err = err
		w.changes <- c
		return
	}
	w.send(offer, offerReceive, wr, t)
	wr.Close()
	w.dropOffer(offer)

	// The read loop waits here, so changes stay in order. The content is never
	// our own, which would need the read loop to answer.
	data, err := readAll(r)
	r.Close()
	if err != nil {
		c.Err = err
	} else {
		c.Text, c.HasText = normalize(data), true
	}
	w.changes <- c
}

// readAll reads until the end, and gives up when no data comes.
func readAll(r *os.File) ([]byte, error) {
	var b bytes.Buffer
	for {
		r.SetReadDeadline(time.Now().Add(stallTimeout))
		_, err := io.CopyN(&b, r, 64<<10)
		switch {
		case err == io.EOF:
			return b.Bytes(), nil
		case errors.Is(err, os.ErrDeadlineExceeded):
			return nil, errStalled
		case err != nil:
			return nil, err
		}
	}
}

func (w *wayland) dropOffer(id uint32) {
	w.send(id, offerDestroy, nil)
	delete(w.offers, id)
}

// newID returns an unused object id. Ids are not reused: a client has 4
// billion of them.
func (w *wayland) newID() uint32 {
	id := w.nextID
	w.nextID++
	return id
}

// send writes one request. Arguments are uint32 or string. A write error also
// ends the read loop, so callers may ignore it.
func (w *wayland) send(obj uint32, op uint16, f *os.File, args ...any) error {
	b := make([]byte, 8)
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			b = binary.NativeEndian.AppendUint32(b, a)
		case string:
			b = binary.NativeEndian.AppendUint32(b, uint32(len(a)+1))
			b = append(b, a...)
			b = append(b, make([]byte, 4-len(a)%4)...) // ending zero and padding
		default:
			panic(fmt.Sprintf("cannot send %T", a))
		}
	}
	binary.NativeEndian.PutUint32(b[0:], obj)
	binary.NativeEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(op))
	var oob []byte
	if f != nil {
		oob = syscall.UnixRights(int(f.Fd()))
	}
	_, _, err := w.conn.WriteMsgUnix(b, oob, nil)
	return err
}

// next returns the next event.
func (w *wayland) next() (obj uint32, op uint16, args *message, err error) {
	for {
		if len(w.buf) >= 8 {
			head := binary.NativeEndian.Uint32(w.buf[4:])
			size := int(head >> 16)
			if size < 8 {
				return 0, 0, nil, errors.New("invalid Wayland message")
			}
			if len(w.buf) >= size {
				obj = binary.NativeEndian.Uint32(w.buf)
				args = &message{w.buf[8:size]}
				w.buf = w.buf[size:]
				return obj, uint16(head), args, nil
			}
		}
		data := make([]byte, 4096)
		oob := make([]byte, 256)
		n, oobn, _, _, err := w.conn.ReadMsgUnix(data, oob)
		if err != nil {
			return 0, 0, nil, err
		}
		if n == 0 {
			return 0, 0, nil, errors.New("the compositor closed the connection")
		}
		w.buf = append(w.buf, data[:n]...)
		msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return 0, 0, nil, err
		}
		for _, m := range msgs {
			if fds, err := syscall.ParseUnixRights(&m); err == nil {
				w.fds = append(w.fds, fds...)
			}
		}
	}
}

func (w *wayland) takeFD() (int, error) {
	if len(w.fds) == 0 {
		return 0, errors.New("the compositor sent no file descriptor")
	}
	fd := w.fds[0]
	w.fds = w.fds[1:]
	return fd, nil
}

// message reads event arguments. Missing data reads as zero values.
type message struct{ b []byte }

func (m *message) uint() uint32 {
	if len(m.b) < 4 {
		m.b = nil
		return 0
	}
	v := binary.NativeEndian.Uint32(m.b)
	m.b = m.b[4:]
	return v
}

func (m *message) string() string {
	n := int(m.uint())
	padded := (n + 3) &^ 3
	if n == 0 || padded > len(m.b) {
		m.b = nil
		return ""
	}
	s := string(m.b[:n-1])
	m.b = m.b[padded:]
	return s
}

func protocolError(args *message) error {
	obj, code, text := args.uint(), args.uint(), args.string()
	return fmt.Errorf("Wayland error on object %d, code %d: %s", obj, code, text)
}
