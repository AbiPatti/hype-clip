package clipper

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// Journal is every clip we know of, in memory and in a JSON Lines file. A change appends the whole
// clip again and the last line for an ID wins, so a crash can only damage the line being written.
// Safe for concurrent use.
type Journal struct {
	mu    sync.Mutex
	file  *os.File // nil keeps everything in memory
	clips map[string]Clip
	order []string // IDs, oldest first
}

// OpenJournal reads the file if it exists. An empty path keeps clips in memory only.
func OpenJournal(path string) (*Journal, error) {
	j := &Journal{clips: map[string]Clip{}}
	if path == "" {
		return j, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var c Clip
		// A line that doesn't parse was cut off by a crash.
		if json.Unmarshal(line, &c) == nil && c.ID != "" {
			j.remember(c)
		}
		if errors.Is(err, io.EOF) {
			if len(bytes.TrimSpace(line)) > 0 {
				// Start on a fresh line, or the next clip would be lost along with the damaged one.
				_, err = f.WriteString("\n")
			} else {
				err = nil
			}
		}
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			break
		}
	}
	j.file = f
	return j, nil
}

// ReadFinished loads the finished clips from a journal file without touching it. Changes to the result
// stay in memory. A missing file is an empty journal.
func ReadFinished(path string) (*Journal, error) {
	j := &Journal{clips: map[string]Clip{}}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for line := range bytes.Lines(raw) {
		var c Clip
		if json.Unmarshal(line, &c) == nil && c.ID != "" {
			j.remember(c)
		}
	}
	j.order = slices.DeleteFunc(j.order, func(id string) bool {
		working := j.clips[id].working()
		if working {
			delete(j.clips, id)
		}
		return working
	})
	return j, nil
}

func (j *Journal) remember(c Clip) {
	if _, known := j.clips[c.ID]; !known {
		j.order = append(j.order, c.ID)
	}
	j.clips[c.ID] = c
}

// Save records the clip's current state. On error the change is still remembered in memory.
func (j *Journal) Save(c Clip) error {
	line, err := json.Marshal(c)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.remember(c)
	if j.file == nil {
		return nil
	}
	_, err = j.file.Write(append(line, '\n'))
	return err
}

func (j *Journal) Get(id string) (Clip, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	c, ok := j.clips[id]
	return c, ok
}

// All returns every clip, newest first.
func (j *Journal) All() []Clip {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]Clip, 0, len(j.order))
	for _, id := range slices.Backward(j.order) {
		out = append(out, j.clips[id])
	}
	return out
}

func (j *Journal) Close() error {
	if j.file == nil {
		return nil
	}
	return j.file.Close()
}
