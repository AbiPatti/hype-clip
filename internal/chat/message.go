// Package chat holds the normalized chat message every HypeClip component works with,
// independent of how it arrived (live EventSub, a recorded file, or the load generator).
package chat

import "time"

type Message struct {
	ID           string  `json:"id"`
	ChannelID    string  `json:"channel_id"`
	ChannelLogin string  `json:"channel_login"`
	UserID       string  `json:"user_id"`
	UserLogin    string  `json:"user_login"`
	UserName     string  `json:"user_name"`
	Color        string  `json:"color,omitempty"`
	Text         string  `json:"text"`
	Emotes       []Emote `json:"emotes,omitempty"`
	// SentAt is Twitch's timestamp for the message. Latency is measured from here,
	// so it must come from Twitch, not from our clock.
	SentAt     time.Time `json:"sent_at"`
	ReceivedAt time.Time `json:"received_at"`
}

// Emote is a native Twitch emote. Third-party emotes (7TV, BTTV, FFZ) arrive as
// plain text and have to be matched against those providers' emote sets separately.
type Emote struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
