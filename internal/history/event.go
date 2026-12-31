// Package history defines the record of a finished clip as it travels to permanent storage. The
// clipper writes it and the persist Lambda reads it.
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Version changes when a reader of the old format would misread the new one.
const Version = 1

// Event is one finished clip. It never changes once sent, so saving it again is harmless.
type Event struct {
	Version  int    `json:"version"`
	ID       string `json:"id"`
	Channel  string `json:"channel"`
	TwitchID string `json:"twitch_id"`

	Score    float64 `json:"score"`
	Rate     float64 `json:"rate"`
	Normal   float64 `json:"normal"`
	Chatters int     `json:"chatters"`
	TopWord  string  `json:"top_word"`

	URL          string  `json:"url"`
	EmbedURL     string  `json:"embed_url"`
	ThumbnailURL string  `json:"thumbnail_url"`
	Duration     float64 `json:"duration"` // seconds

	SpikeAt   time.Time `json:"spike_at"`
	CreatedAt time.Time `json:"created_at"`
	ReadyAt   time.Time `json:"ready_at"`
}

// Parse reads an event and checks what storage depends on. An error means retrying can't help.
func Parse(data []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(data, &e); err != nil {
		return Event{}, fmt.Errorf("not a clip event: %w", err)
	}
	switch {
	case e.Version != Version:
		return Event{}, fmt.Errorf("unknown event version %d", e.Version)
	case e.ID == "":
		return Event{}, errors.New("event has no id")
	case e.Channel == "":
		return Event{}, errors.New("event has no channel")
	case e.SpikeAt.IsZero():
		return Event{}, errors.New("event has no spike_at")
	}
	return e, nil
}

// Moment is the sort key within a channel. The time comes first and has a fixed width, so sorting
// the text sorts by time. The same clip always gets the same key.
func (e Event) Moment() string {
	return e.SpikeAt.UTC().Format("2006-01-02T15:04:05Z") + "#" + e.ID
}
