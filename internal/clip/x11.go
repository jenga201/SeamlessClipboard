package clip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

const (
	// transferProperty is the window property that receives clipboard content.
	transferProperty = "SEAMLESS_CLIPBOARD"

	// maxX11Offer is the most text this program can give to an X11 application.
	// More needs the INCR protocol, which is not implemented yet.
	maxX11Offer = 200 << 10
)

type x11 struct {
	conn    *xgb.Conn
	win     xproto.Window
	changes chan Change
	offers  chan func() (string, error)
	done    chan struct{}
	err     error // set before changes is closed

	atoms map[string]xproto.Atom
	names map[xproto.Atom]string

	// The rest is used by the event loop only.
	read     func() (string, error) // gives the content we offer
	setTime  xproto.Timestamp       // when we took the clipboard
	pending  *Change                // change that is being read
	asked    xproto.Atom            // format we are waiting for
	readTime xproto.Timestamp       // time of the pending change
}

func openX11() (Clipboard, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, err
	}
	x := &x11{
		conn:    conn,
		changes: make(chan Change, 16),
		offers:  make(chan func() (string, error)),
		done:    make(chan struct{}),
		atoms:   map[string]xproto.Atom{},
		names:   map[xproto.Atom]string{},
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

func (x *x11) Offer(read func() (string, error)) error {
	select {
	case x.offers <- read:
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
			if ev != nil {
				events <- ev
			}
		}
	}()
	timeout := time.NewTimer(0)
	<-timeout.C
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				x.err = errors.New("the X server closed the connection")
				return
			}
			x.handle(ev, timeout)
		case read := <-x.offers:
			x.read = read
			// Changing a property gives an event with the server time, which
			// the rules for selections ask for.
			xproto.ChangeProperty(x.conn, xproto.PropModeReplace, x.win, x.atoms[Marker],
				xproto.AtomInteger, 32, 0, nil)
		case <-timeout.C:
			if x.pending != nil {
				x.pending.Err = errors.New("the application did not answer")
				x.report()
			}
		}
	}
}

func (x *x11) handle(ev xgb.Event, timeout *time.Timer) {
	switch ev := ev.(type) {
	case xproto.PropertyNotifyEvent:
		if ev.Atom == x.atoms[Marker] {
			x.setTime = ev.Time
			xproto.SetSelectionOwner(x.conn, x.win, x.atoms["CLIPBOARD"], ev.Time)
		}
	case xfixes.SelectionNotifyEvent:
		if ev.Owner == xproto.WindowNone {
			x.pending = nil
			x.changes <- Change{} // the clipboard is empty
			return
		}
		x.pending = &Change{}
		x.readTime = ev.SelectionTimestamp
		x.ask("TARGETS")
		timeout.Reset(readTextDeadline)
	case xproto.SelectionNotifyEvent:
		if x.pending != nil && ev.Target == x.asked && ev.Time == x.readTime {
			x.received(ev)
		}
	case xproto.SelectionRequestEvent:
		x.serve(ev)
	}
}

func (x *x11) ask(format string) {
	x.asked = x.atoms[format]
	xproto.ConvertSelection(x.conn, x.win, x.atoms["CLIPBOARD"], x.asked,
		x.atoms[transferProperty], x.readTime)
}

func (x *x11) report() {
	x.changes <- *x.pending
	x.pending = nil
}

// received handles the answer to ask.
func (x *x11) received(ev xproto.SelectionNotifyEvent) {
	if ev.Property == xproto.AtomNone {
		x.pending.Err = errors.New("the application refused to give the content")
		x.report()
		return
	}
	p, err := xproto.GetProperty(x.conn, true, x.win, ev.Property,
		xproto.GetPropertyTypeAny, 0, maxText/4).Reply()
	switch {
	case err != nil:
		x.pending.Err = err
	case ev.Target == x.atoms["TARGETS"]:
		var types []string
		for b := p.Value; len(b) >= 4; b = b[4:] {
			types = append(types, x.atomName(xproto.Atom(xgb.Get32(b))))
		}
		*x.pending = newChange(types)
		if t := textType(types); t != "" && !x.pending.Own {
			x.ask(t)
			return
		}
	case p.Type == x.atoms["INCR"] || p.BytesAfter > 0:
		x.pending.Err = errors.New("the text is large and needs INCR, which this test does not have")
	default:
		x.pending.Text = string(p.Value)
	}
	x.report()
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
	case name == "TARGETS":
		var b []byte
		for _, n := range append([]string{"TARGETS", "TIMESTAMP", Marker}, textTypes...) {
			b = binary.LittleEndian.AppendUint32(b, uint32(x.atoms[n]))
		}
		x.answer(ev, xproto.AtomAtom, 32, b)
	case name == "TIMESTAMP":
		x.answer(ev, xproto.AtomInteger, 32, binary.LittleEndian.AppendUint32(nil, uint32(x.setTime)))
	case x.read != nil && slices.Contains(textTypes, name):
		read := x.read
		go func() {
			if text, err := read(); err == nil && len(text) <= maxX11Offer {
				x.answer(ev, ev.Target, 8, []byte(text))
			} else {
				x.refuse(ev)
			}
		}()
	default:
		x.refuse(ev) // we do not have this format
	}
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
