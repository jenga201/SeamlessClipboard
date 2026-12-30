package node

import (
	"io"
	"sync"
)

// stream is data that comes in while others read it.
type stream struct {
	mu    sync.Mutex
	more  *sync.Cond
	data  []byte
	ended bool
	err   error
}

func newStream() *stream {
	s := &stream{}
	s.more = sync.NewCond(&s.mu)
	return s
}

// add gives the new size.
func (s *stream) add(b []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append(s.data, b...)
	s.more.Broadcast()
	return len(s.data)
}

func (s *stream) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended, s.err = true, err
	}
	s.more.Broadcast()
}

// copy writes the data to w until the end. If whole, it first waits until all
// data is there.
func (s *stream) copy(w io.Writer, whole bool) error {
	for done := 0; ; {
		s.mu.Lock()
		for !s.ended && (whole || len(s.data) == done) {
			s.more.Wait()
		}
		data, ended, err := s.data[done:], s.ended, s.err
		s.mu.Unlock()
		if err != nil {
			return err
		}
		if len(data) > 0 {
			if _, err := w.Write(data); err != nil {
				return err
			}
			done += len(data)
		} else if ended {
			return nil
		}
	}
}
