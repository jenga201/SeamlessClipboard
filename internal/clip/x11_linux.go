package clip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

const (
	// transferProperty is the window property that receives clipboard content.
	transferProperty = "SEAMLESS_CLIPBOARD"

	// maxPart is the most data in one X11 request. Longer content goes in
	// parts, with the INCR protocol.
	maxPart = 200 << 10
)

type x11 struct {
	conn    *xgb.Conn
	win     xproto.Window
	changes chan Change
	calls   chan func() // work for the event loop
	done    chan struct{}
	err     error // set before changes is closed

	wayland bool // this is Xwayland

	atoms map[string]xproto.Atom
	names map[xproto.Atom]string

	// The rest is used by the event loop only.

	read    ReadFunc         // content we offer, nil if none
	setTime xproto.Timestamp // when we took or gave up the clipboard

	reading *incoming
	sending map[target]*outgoing
}

// incoming is a clipboard change that is being read.
type incoming struct {
	change   Change
	time     xproto.Timestamp
	asked    xproto.Atom // format we are waiting for
	parts    bool        // the text comes in parts
	data     []byte
	deadline time.Time
}

// target is the place where an application receives content.
type target struct {
	window   xproto.Window
	property xproto.Atom
}

// outgoing is content that goes to an application in parts.
type outgoing struct {
	format   xproto.Atom
	rest     string
	deadline time.Time
}

func openX11() (Clipboard, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, err
	}
	x := &x11{
		conn:    conn,
		changes: make(chan Change, 16),
		calls:   make(chan func()),
		done:    make(chan struct{}),
		wayland: os.Getenv("WAYLAND_DISPLAY") != "",
		atoms:   map[string]xproto.Atom{},
		names:   map[xproto.Atom]string{},
		sending: map[target]*outgoing{},
	}
	if err := x.setup(); err != nil {
		conn.Close()
		return nil, err
	}
	go x.run()
	return x, nil
}

func (x *x11) Name() string           { return "X11, XFixes" }
func (x *x11) Changes() <-chan Change { return x.changes }
func (x *x11) Err() error             { return x.err }

func (x *x11) setup() error {
	if err := xfixes.Init(x.conn); err != nil {
		return err
	}
	if _, err := xfixes.QueryVersion(x.conn, 5, 0).Reply(); err != nil {
		return err
	}
	for _, name := range append([]string{"CLIPBOARD", "TARGETS", "TIMESTAMP", "INCR", transferProperty, Marker}, textTypes...) {
		r, err := xproto.InternAtom(x.conn, false, uint16(len(name)), name).Reply()
		if err != nil {
			return err
		}
		x.atoms[name], x.names[r.Atom] = r.Atom, name
	}
	win, err := xproto.NewWindowId(x.conn)
	if err != nil {
		return err
	}
	x.win = win
	screen := xproto.Setup(x.conn).DefaultScreen(x.conn)
	// The window is never shown. It only owns and receives the clipboard.
	err = xproto.CreateWindowChecked(x.conn, 0, win, screen.Root, 0, 0, 1, 1, 0,
		xproto.WindowClassInputOnly, screen.RootVisual,
		xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check()
	if err != nil {
		return err
	}
	return xfixes.SelectSelectionInputChecked(x.conn, win, x.atoms["CLIPBOARD"],
		xfixes.SelectionEventMaskSetSelectionOwner|
			xfixes.SelectionEventMaskSelectionWindowDestroy|
			xfixes.SelectionEventMaskSelectionClientClose).Check()
}

func (x *x11) Offer(read ReadFunc) error {
	return x.call(func() {
		x.read = read
		x.touch()
	})
}

func (x *x11) Withdraw() error {
	return x.call(func() {
		if x.read != nil {
			x.read = nil
			x.touch()
		}
	})
}

// touch asks for the server time, which the rules for selections need. The
// answer is a change event of the Marker property, and calls setOwner.
func (x *x11) touch() {
	xproto.ChangeProperty(x.conn, xproto.PropModeReplace, x.win, x.atoms[Marker],
		xproto.AtomInteger, 32, 0, nil)
}

// setOwner makes the clipboard ours, or empties it if we offer nothing.
func (x *x11) setOwner(now xproto.Timestamp) {
	owner := x.win
	if x.read == nil {
		r, err := xproto.GetSelectionOwner(x.conn, x.atoms["CLIPBOARD"]).Reply()
		if err != nil || r.Owner != x.win {
			return // something else was copied
		}
		owner = xproto.WindowNone
	}
	x.setTime = now
	xproto.SetSelectionOwner(x.conn, owner, x.atoms["CLIPBOARD"], now)
}

// call runs f on the event loop.
func (x *x11) call(f func()) error {
	select {
	case x.calls <- f:
		return nil
	case <-x.done:
		return x.err
	}
}

func (x *x11) run() {
	defer close(x.changes)
	defer x.conn.Close()
	defer close(x.done)
	events := make(chan xgb.Event)
	go func() {
		defer close(events)
		for {
			ev, err := x.conn.WaitForEvent()
			if ev == nil && err == nil {
				return // the connection is closed
			}
			// An error here is an answer to an application that is already
			// gone. It does not affect this connection.
			if ev == nil {
				continue
			}
			select {
			case events <- ev:
			case <-x.done:
				return
			}
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				x.err = errors.New("the X server closed the connection")
				return
			}
			x.handle(ev)
		case f := <-x.calls:
			f()
		case now := <-tick.C:
			if x.reading != nil && now.After(x.reading.deadline) {
				x.fail(errStalled)
			}
			for t, o := range x.sending {
				if now.After(o.deadline) {
					x.stopSending(t)
				}
			}
		}
	}
}

func (x *x11) handle(ev xgb.Event) {
	switch ev := ev.(type) {
	case xproto.PropertyNotifyEvent:
		if ev.Window != x.win {
			if ev.State == xproto.PropertyDelete {
				x.sendPart(target{ev.Window, ev.Atom})
			}
			return
		}
		if ev.State != xproto.PropertyNewValue {
			return
		}
		switch ev.Atom {
		case x.atoms[Marker]:
			x.setOwner(ev.Time)
		case x.atoms[transferProperty]:
			if x.reading != nil && x.reading.parts {
				x.receivePart()
			}
		}
	case xfixes.SelectionNotifyEvent:
		x.changed(ev)
	case xproto.SelectionNotifyEvent:
		if x.reading != nil && ev.Target == x.reading.asked && ev.Time == x.reading.time {
			x.received(ev)
		}
	case xproto.SelectionRequestEvent:
		x.serve(ev)
	}
}

// changed starts to read the new clipboard content.
func (x *x11) changed(ev xfixes.SelectionNotifyEvent) {
	x.reading = nil
	switch ev.Owner {
	case x.win:
		x.changes <- Change{Own: true}
	case xproto.WindowNone:
		if ev.SelectionTimestamp == x.setTime && x.read == nil {
			x.changes <- Change{Own: true} // Withdraw
			return
		}
		x.read = nil
		// When an application closes, its content is lost but not cleared. On
		// Wayland the desktop owns the clipboard for all its applications, so
		// there the two look the same.
		x.changes <- Change{Cleared: !x.wayland && ev.Subtype == xfixes.SelectionEventSetSelectionOwner}
	default:
		x.read = nil
		x.reading = &incoming{time: ev.SelectionTimestamp}
		x.ask("TARGETS")
	}
}

func (x *x11) ask(format string) {
	r := x.reading
	r.asked = x.atoms[format]
	r.deadline = time.Now().Add(stallTimeout)
	xproto.DeleteProperty(x.conn, x.win, x.atoms[transferProperty])
	xproto.ConvertSelection(x.conn, x.win, x.atoms["CLIPBOARD"], r.asked,
		x.atoms[transferProperty], r.time)
}

func (x *x11) report() {
	c := x.reading.change
	x.reading = nil
	x.changes <- c
}

func (x *x11) fail(err error) {
	x.reading.change.Err = err
	x.report()
}

// received handles the answer to ask.
func (x *x11) received(ev xproto.SelectionNotifyEvent) {
	r := x.reading
	if ev.Property == xproto.AtomNone {
		x.fail(errors.New("the application refused to give the content"))
		return
	}
	data, typ, err := x.takeProperty()
	switch {
	case err != nil:
		x.fail(err)
	case ev.Target == x.atoms["TARGETS"]:
		var types []string
		for ; len(data) >= 4; data = data[4:] {
			types = append(types, x.atomName(xproto.Atom(xgb.Get32(data))))
		}
		r.change = newChange(types)
		if t := textType(types); t != "" && !r.change.Own {
			x.ask(t)
			return
		}
		x.report()
	case typ == x.atoms["INCR"]:
		// takeProperty deleted the property, which asks for the first part.
		r.parts = true
		r.deadline = time.Now().Add(stallTimeout)
	default:
		r.change.Text, r.change.HasText = normalize(data), true
		x.report()
	}
}

func (x *x11) receivePart() {
	r := x.reading
	data, _, err := x.takeProperty()
	if err != nil {
		x.fail(err)
		return
	}
	if len(data) == 0 {
		r.change.Text, r.change.HasText = normalize(r.data), true
		x.report()
		return
	}
	r.data = append(r.data, data...)
	r.deadline = time.Now().Add(stallTimeout)
}

// takeProperty reads and deletes the transfer property.
func (x *x11) takeProperty() (data []byte, typ xproto.Atom, err error) {
	const words = 256 << 10
	for {
		// The server deletes the property only with its last piece.
		p, err := xproto.GetProperty(x.conn, true, x.win, x.atoms[transferProperty],
			xproto.GetPropertyTypeAny, uint32(len(data)/4), words).Reply()
		if err != nil {
			return nil, 0, err
		}
		data = append(data, p.Value...)
		if p.BytesAfter == 0 {
			return data, p.Type, nil
		}
	}
}

func (x *x11) atomName(a xproto.Atom) string {
	if n, ok := x.names[a]; ok {
		return n
	}
	r, err := xproto.GetAtomName(x.conn, a).Reply()
	if err != nil {
		return fmt.Sprintf("atom %d", a)
	}
	x.names[a] = r.Name
	return r.Name
}

// serve answers an application that pastes our content.
func (x *x11) serve(ev xproto.SelectionRequestEvent) {
	if ev.Property == xproto.AtomNone { // old clients
		ev.Property = ev.Target
	}
	name := x.names[ev.Target]
	switch {
	case x.read == nil:
		x.refuse(ev)
	case name == "TARGETS":
		var b []byte
		for _, n := range append([]string{"TARGETS", "TIMESTAMP", Marker}, textTypes...) {
			b = binary.LittleEndian.AppendUint32(b, uint32(x.atoms[n]))
		}
		x.answer(ev, xproto.AtomAtom, 32, b)
	case name == "TIMESTAMP":
		x.answer(ev, xproto.AtomInteger, 32, binary.LittleEndian.AppendUint32(nil, uint32(x.setTime)))
	case slices.Contains(textTypes, name):
		read := x.read
		go func() {
			text, err := read()
			x.call(func() {
				switch {
				case err != nil:
					x.refuse(ev)
				case len(text) <= maxPart:
					x.answer(ev, ev.Target, 8, []byte(text))
				default:
					x.sendParts(ev, text)
				}
			})
		}()
	default:
		x.refuse(ev) // we do not have this format
	}
}

func (x *x11) sendParts(ev xproto.SelectionRequestEvent, text string) {
	// The application deletes the property when it is ready for a part.
	xproto.ChangeWindowAttributes(x.conn, ev.Requestor, xproto.CwEventMask,
		[]uint32{xproto.EventMaskPropertyChange})
	x.sending[target{ev.Requestor, ev.Property}] = &outgoing{
		format:   ev.Target,
		rest:     text,
		deadline: time.Now().Add(stallTimeout),
	}
	x.answer(ev, x.atoms["INCR"], 32, binary.LittleEndian.AppendUint32(nil, uint32(len(text))))
}

func (x *x11) sendPart(t target) {
	o := x.sending[t]
	if o == nil {
		return
	}
	part := o.rest[:min(len(o.rest), maxPart)]
	o.rest = o.rest[len(part):]
	o.deadline = time.Now().Add(stallTimeout)
	xproto.ChangeProperty(x.conn, xproto.PropModeReplace, t.window, t.property, o.format,
		8, uint32(len(part)), []byte(part))
	if part == "" { // an empty part is the end
		x.stopSending(t)
	}
}

func (x *x11) stopSending(t target) {
	delete(x.sending, t)
	for other := range x.sending {
		if other.window == t.window {
			return
		}
	}
	xproto.ChangeWindowAttributes(x.conn, t.window, xproto.CwEventMask, []uint32{0})
}

func (x *x11) answer(ev xproto.SelectionRequestEvent, typ xproto.Atom, format byte, data []byte) {
	xproto.ChangeProperty(x.conn, xproto.PropModeReplace, ev.Requestor, ev.Property, typ,
		format, uint32(len(data)/int(format/8)), data)
	x.notify(ev)
}

func (x *x11) refuse(ev xproto.SelectionRequestEvent) {
	ev.Property = xproto.AtomNone
	x.notify(ev)
}

func (x *x11) notify(ev xproto.SelectionRequestEvent) {
	xproto.SendEvent(x.conn, false, ev.Requestor, 0, string(xproto.SelectionNotifyEvent{
		Time: ev.Time, Requestor: ev.Requestor, Selection: ev.Selection,
		Target: ev.Target, Property: ev.Property,
	}.Bytes()))
}
