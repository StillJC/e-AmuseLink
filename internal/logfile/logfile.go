// Package logfile writes a log file that rotates at a fixed size and keeps a fixed number of old files, so the logs
// never grow beyond a known bound.
package logfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Writer is safe for concurrent use. Writes longer than maxWrite bytes are cut short, so one runaway message cannot
// fill a file.
type Writer struct {
	mu       sync.Mutex
	path     string // the current file: <dir>/<name>.log; older ones are <name>.1.log ... <name>.<keep>.log
	maxBytes int64
	keep     int
	file     *os.File
	size     int64
	closed   bool

	onError func(error) // see ReportErrors
	failing bool        // the last write or rotation failed and was reported
}

// ReportErrors makes the writer call f, outside its lock, when writing or rotating starts failing, once until it
// succeeds again. A logger discards its writer's errors, so without this a log that stops working would say nothing.
func (w *Writer) ReportErrors(f func(error)) {
	w.mu.Lock()
	w.onError = f
	w.mu.Unlock()
}

const maxWrite = 8 << 10

// Open opens (appending to) <dir>/<name>.log. At most keep older files of at most maxBytes each are kept.
func Open(dir, name string, maxBytes int64, keep int) (*Writer, error) {
	w := &Writer{path: filepath.Join(dir, name+".log"), maxBytes: maxBytes, keep: keep}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Writer) open() error {
	f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.file, w.size = f, info.Size()
	return nil
}

func (w *Writer) rotated(n int) string {
	ext := filepath.Ext(w.path)
	return fmt.Sprintf("%s.%d%s", w.path[:len(w.path)-len(ext)], n, ext)
}

// rotate renames the current file to <name>.1.log, shifting older ones up and dropping the oldest, and opens a new
// current file. If a rename fails, for example because another program has an old log open, rotation stops there,
// the error is returned, and the current file stays open for writing: the log runs over its size bound rather than
// losing messages.
func (w *Writer) rotate() error {
	var errs []error
	if err := os.Remove(w.rotated(w.keep)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for n := w.keep - 1; n >= 1 && len(errs) == 0; n-- {
		if err := os.Rename(w.rotated(n), w.rotated(n+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if err := w.file.Close(); err != nil {
		errs = append(errs, err)
	}
	w.file = nil
	if w.keep > 0 {
		if err := os.Rename(w.path, w.rotated(1)); err != nil {
			errs = append(errs, err)
		}
	} else if err := os.Remove(w.path); err != nil {
		errs = append(errs, err)
	}
	if err := w.open(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, problem, err := w.write(p)
	var report func(error)
	if problem == nil {
		w.failing = false
	} else if !w.failing {
		w.failing = true
		report = w.onError
	}
	w.mu.Unlock()
	if report != nil {
		report(problem)
	}
	return n, err
}

// write returns the problem to report, if any, and the error for the caller, which is nil when the message was
// written even though rotation failed.
func (w *Writer) write(p []byte) (n int, problem, err error) {
	n = len(p)
	if len(p) > maxWrite {
		p = append(p[:maxWrite:maxWrite], "...[cut]\n"...)
	}
	if w.closed {
		return 0, nil, os.ErrClosed
	}

	var rotateErr error
	if w.file != nil && w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		rotateErr = w.rotate()
	}
	if w.file == nil {
		if err := w.open(); err != nil {
			err = fmt.Errorf("log file %s: %w", w.path, errors.Join(rotateErr, err))
			return 0, err, err
		}
	}
	written, werr := w.file.Write(p)
	w.size += int64(written)
	if werr != nil {
		err = fmt.Errorf("log file %s: %w", w.path, errors.Join(rotateErr, werr))
		return 0, err, err
	}
	if rotateErr != nil {
		return n, fmt.Errorf("log file %s could not be rotated, so it is growing past its size limit: %w", w.path, rotateErr), nil
	}
	return n, nil, nil
}

func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}
