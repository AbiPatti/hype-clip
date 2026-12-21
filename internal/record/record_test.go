package record

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

var start = time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)

func msg(channel, text string, after time.Duration) chat.Message {
	return chat.Message{ChannelLogin: channel, Text: text, ReceivedAt: start.Add(after)}
}

func writeAll(t *testing.T, dir string, msgs ...chat.Message) {
	t.Helper()
	w, err := NewWriter(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if err := w.Write(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRotatesDailyAndCountsCoverage(t *testing.T) {
	dir := t.TempDir()
	writeAll(t, dir,
		msg("a", "1", 0),
		msg("b", "1", 0),
		msg("a", "2", 2*time.Minute), // past midnight
		msg("a", "3", time.Hour),     // recorder was off in between
		msg("a", "4", time.Hour+time.Minute),
	)
	for _, day := range []string{"2026-01-01", "2026-01-02"} {
		if _, err := os.Stat(filepath.Join(dir, "a", day+".jsonl")); err != nil {
			t.Error(err)
		}
	}
	stats, err := Stats(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[0].Messages != 4 || stats[1].Messages != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats[0].Covered != 3*time.Minute {
		t.Errorf("covered = %v, want 3m", stats[0].Covered)
	}
}

func TestRecoversFromTruncatedLine(t *testing.T) {
	dir := t.TempDir()
	writeAll(t, dir, msg("a", "before", 0))
	path := filepath.Join(dir, "a", "2026-01-01.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, `{"id":"cut o`...), 0o644); err != nil {
		t.Fatal(err)
	}
	writeAll(t, dir, msg("a", "after", time.Second))

	var got []string
	skipped, err := ReadFile(path, func(m chat.Message) error {
		got = append(got, m.Text)
		return nil
	})
	if err != nil || skipped != 1 || len(got) != 2 || got[1] != "after" {
		t.Fatalf("got %v, skipped %d, err %v", got, skipped, err)
	}
}

func TestLimitCountsEarlierRuns(t *testing.T) {
	dir := t.TempDir()
	writeAll(t, dir, msg("a", "1", 0))
	size, err := dirSize(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(dir, size+10)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Write(msg("a", "2", 0)); !errors.Is(err, ErrLimit) {
		t.Fatalf("err = %v, want ErrLimit", err)
	}
}
