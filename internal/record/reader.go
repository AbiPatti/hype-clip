package record

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// maxGap is the longest silence that still counts as recorded time. Longer gaps are treated as
// the recorder being off, so covered hours are under-reported rather than inflated.
const maxGap = 5 * time.Minute

// ReadFile calls fn for each message in order. Lines that don't parse, such as one cut off by a
// crash, are skipped and counted.
func ReadFile(path string, fn func(chat.Message) error) (skipped int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var m chat.Message
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			skipped++
			continue
		}
		if err := fn(m); err != nil {
			return skipped, err
		}
	}
	return skipped, sc.Err()
}

type ChannelStats struct {
	Channel  string
	Messages int
	Skipped  int
	Covered  time.Duration
}

// Stats summarizes every channel recorded under dir.
func Stats(dir string) ([]ChannelStats, error) {
	// Glob sorts its results, and ISO dates sort chronologically.
	files, err := filepath.Glob(filepath.Join(dir, "*", "*"+ext))
	if err != nil {
		return nil, err
	}
	var out []ChannelStats
	var last time.Time
	for _, path := range files {
		channel := filepath.Base(filepath.Dir(path))
		if len(out) == 0 || out[len(out)-1].Channel != channel {
			out = append(out, ChannelStats{Channel: channel})
			last = time.Time{}
		}
		s := &out[len(out)-1]
		skipped, err := ReadFile(path, func(m chat.Message) error {
			if gap := m.ReceivedAt.Sub(last); !last.IsZero() && gap > 0 && gap <= maxGap {
				s.Covered += gap
			}
			last = m.ReceivedAt
			s.Messages++
			return nil
		})
		s.Skipped += skipped
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
