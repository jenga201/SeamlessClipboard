package link

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	pingInterval = 5 * time.Second
	idleTimeout  = 15 * time.Second // three pings

	// MaxBody is the largest body of one message.
	MaxBody = 16 << 20

	maxHeader = 4 << 10
)

// Message is one message between two computers. What the fields mean is up to
// the user of this package. An empty Type is a ping.
type Message struct {
	Type   string `json:"type,omitempty"`
	ID     uint64 `json:"id,omitempty"`
	Origin string `json:"origin,omitempty"`
	Time   int64  `json:"time,omitempty"`
	Size   int    `json:"size,omitempty"`
	Format string `json:"format,omitempty"`
	Parts  []Part `json:"parts,omitempty"`
	Error  string `json:"error,omitempty"`
	Body   []byte `json:"-"`
}

// Part describes content in one format.
type Part struct {
	Format string `json:"format"`
	Size   int    `json:"size"`
	Here   bool   `json:"here,omitempty"` // the body has it; all these follow each other
}

// Conn is a connection to a trusted computer.
type Conn struct {
	Peer Peer

	raw    net.Conn
	dialed bool // this computer started the connection

	messages chan Message
	bulk     chan Message

	once   sync.Once
	closed chan struct{}
	err    error // set before closed is closed
}

func newConn(raw net.Conn, peer Peer, dialed bool) *Conn {
	return &Conn{
		Peer: peer, raw: raw, dialed: dialed,
		messages: make(chan Message, 64),
		bulk:     make(chan Message),
		closed:   make(chan struct{}),
	}
}

// Send queues a message. It never waits: a connection that cannot keep up is
// closed.
func (c *Conn) Send(m Message) {
	select {
	case c.messages <- m:
	default:
		c.close(errors.New("the other computer is too slow"))
	}
}

// SendBulk waits until the message can go out. Messages from Send go first.
func (c *Conn) SendBulk(m Message) error {
	select {
	case c.bulk <- m:
		return nil
	case <-c.closed:
		return c.err
	}
}

func (c *Conn) close(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.closed)
		c.raw.Close()
	})
}

func (c *Conn) write() {
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	w := bufio.NewWriterSize(c.raw, 64<<10)
	for {
		var m Message
		select {
		case m = <-c.messages:
		default:
			select {
			case m = <-c.messages:
			case m = <-c.bulk:
			case <-ping.C:
			case <-c.closed:
				return
			}
		}
		err := writeMessage(w, m)
		if err == nil {
			err = w.Flush()
		}
		if err != nil {
			c.close(err)
			return
		}
	}
}

// read gives each message to handle, until the connection ends.
func (c *Conn) read(handle func(Message)) {
	r := bufio.NewReaderSize(c.raw, 64<<10)
	for {
		m, err := readMessage(r)
		if err != nil {
			c.close(err)
			return
		}
		if m.Type != "" {
			handle(m)
		}
	}
}

// A message is the header length and the body length, 4 bytes each, then the
// header as JSON, then the body.

func writeMessage(w io.Writer, m Message) error {
	if len(m.Body) > MaxBody {
		return fmt.Errorf("message of %d bytes is too large", len(m.Body))
	}
	header, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
	b = binary.BigEndian.AppendUint32(b, uint32(len(m.Body)))
	if _, err := w.Write(append(b, header...)); err != nil {
		return err
	}
	_, err = w.Write(m.Body)
	return err
}

func readMessage(r io.Reader) (Message, error) {
	var m Message
	var lengths [8]byte
	if _, err := io.ReadFull(r, lengths[:]); err != nil {
		return m, err
	}
	header := binary.BigEndian.Uint32(lengths[:4])
	body := binary.BigEndian.Uint32(lengths[4:])
	if header > maxHeader || body > MaxBody {
		return m, errors.New("invalid message")
	}
	b := make([]byte, header+body)
	if _, err := io.ReadFull(r, b); err != nil {
		return m, err
	}
	if err := json.Unmarshal(b[:header], &m); err != nil {
		return m, fmt.Errorf("invalid message: %w", err)
	}
	m.Body = b[header:]
	return m, nil
}

// timedConn ends a connection when no bytes move for idleTimeout.
type timedConn struct{ net.Conn }

func (c timedConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(idleTimeout))
	return c.Conn.Read(b)
}

func (c timedConn) Write(b []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(idleTimeout))
	return c.Conn.Write(b)
}
