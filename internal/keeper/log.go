package keeper

import (
	"os"
	"sync"
)

// LogFile is a log file with a size limit. A full file is kept once, as .old.
type LogFile struct {
	Path string
	Max  int64

	mu   sync.Mutex
	file *os.File
	size int64
}

func (l *LogFile) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil && l.size+int64(len(b)) > l.Max {
		l.file.Close()
		l.file = nil
		os.Remove(l.Path + ".old")
		os.Rename(l.Path, l.Path+".old")
	}
	if l.file == nil {
		f, err := os.OpenFile(l.Path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return 0, err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return 0, err
		}
		l.file, l.size = f, info.Size()
	}
	n, err := l.file.Write(b)
	l.size += int64(n)
	return n, err
}
