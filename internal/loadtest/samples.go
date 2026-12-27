package loadtest

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/record"
)

const perFile = 2000

var errEnough = errors.New("enough")

// Samples reads message text and emotes from recordings, so the load has realistic lengths and
// words. Commands are left out because hype ignores them, which would look like lost messages.
func Samples(dir string) ([]chat.Message, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []chat.Message
	for _, path := range files {
		n := 0
		_, err := record.ReadFile(path, func(m chat.Message) error {
			if !strings.HasPrefix(m.Text, "!") {
				out = append(out, chat.Message{Text: m.Text, Emotes: m.Emotes})
				n++
			}
			if n == perFile {
				return errEnough
			}
			return nil
		})
		if err != nil && !errors.Is(err, errEnough) {
			return nil, err
		}
	}
	return out, nil
}

// MadeUp is used when nothing has been recorded.
func MadeUp() []chat.Message {
	var out []chat.Message
	for _, text := range []string{"no way he just did that", "LMAO", "what happened", "gg", "that was actually insane, clip it",
		"hello from Brazil", "W W W", "how is this even possible"} {
		out = append(out, chat.Message{Text: text})
	}
	return append(out, chat.Message{Text: "KEKW KEKW", Emotes: []chat.Emote{{ID: "1", Name: "KEKW"}}})
}
