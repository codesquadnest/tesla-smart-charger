package logging

import (
	"os"
	"sync"
)

// File is a log file that starts again when it is full, and keeps the previous one next to it.
type File struct {
	path  string
	limit int64

	mu   sync.Mutex
	file *os.File
	size int64
}

func OpenFile(path string, limit int64) (*File, error) {
	f := &File{path: path, limit: limit}
	return f, f.open()
}

func (f *File) open() error {
	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	f.file, f.size = file, info.Size()
	return nil
}

func (f *File) Write(content []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.size > 0 && f.size+int64(len(content)) > f.limit {
		_ = f.file.Close()
		if err := os.Rename(f.path, f.path+".1"); err != nil {
			_ = os.Remove(f.path)
		}
		if err := f.open(); err != nil {
			return 0, err
		}
	}
	written, err := f.file.Write(content)
	f.size += int64(written)
	return written, err
}

func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.file.Close()
}
