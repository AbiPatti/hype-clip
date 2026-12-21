// Package record stores chat as JSON Lines, one file per channel per UTC day:
// <dir>/<channel>/<yyyy-mm-dd>.jsonl
package record

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

const ext = ".jsonl"

var ErrLimit = errors.New("recording storage limit reached")

// Writer appends messages to disk. Not safe for concurrent use.
type Writer struct {
	dir   string
	limit int64
	used  int64
	files map[string]*dayFile
}

type dayFile struct {
	day string
	f   *os.File
	buf *bufio.Writer
}

// NewWriter counts recordings already in dir towards limit, so the cap holds across runs.
func NewWriter(dir string, limit int64) (*Writer, error) {
	used, err := dirSize(dir)
	if err != nil {
		return nil, err
	}
	return &Writer{dir: dir, limit: limit, used: used, files: map[string]*dayFile{}}, nil
}

// Used is the total size of all recordings in bytes.
func (w *Writer) Used() int64 { return w.used }

func (w *Writer) Write(m chat.Message) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if w.used+int64(len(line)) > w.limit {
		return ErrLimit
	}
	df, err := w.file(m.ChannelLogin, m.ReceivedAt.UTC().Format(time.DateOnly))
	if err != nil {
		return err
	}
	n, err := df.buf.Write(line)
	w.used += int64(n)
	return err
}

func (w *Writer) file(channel, day string) (*dayFile, error) {
	if df := w.files[channel]; df != nil {
		if df.day == day {
			return df, nil
		}
		delete(w.files, channel)
		if err := df.close(); err != nil {
			return nil, err
		}
	}
	df, err := openDay(filepath.Join(w.dir, channel), day)
	if err != nil {
		return nil, err
	}
	w.files[channel] = df
	return df, nil
}

func openDay(dir, day string) (*dayFile, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, day+ext), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if err := endLastLine(f); err != nil {
		f.Close()
		return nil, err
	}
	return &dayFile{day: day, f: f, buf: bufio.NewWriterSize(f, 64<<10)}, nil
}

// endLastLine finishes a line cut off by a crash, so the next message isn't glued onto it.
func endLastLine(f *os.File) error {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	_, err = f.Write([]byte{'\n'})
	return err
}

// Flush hands buffered messages to the OS. A crash of this process loses only what came after.
func (w *Writer) Flush() error {
	var errs []error
	for _, df := range w.files {
		errs = append(errs, df.buf.Flush())
	}
	return errors.Join(errs...)
}

func (w *Writer) Close() error {
	var errs []error
	for _, df := range w.files {
		errs = append(errs, df.close())
	}
	clear(w.files)
	return errors.Join(errs...)
}

func (df *dayFile) close() error { return errors.Join(df.buf.Flush(), df.f.Close()) }

func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ext {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	return total, err
}
