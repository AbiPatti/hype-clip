// Package clipper turns spikes into Twitch clips and remembers what became of each one.
package clipper

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

type Status string

const (
	Creating   Status = "creating"   // Twitch has not said yes yet
	Processing Status = "processing" // Twitch gave an ID and is cutting the video
	Ready      Status = "ready"
	Missed     Status = "missed"  // too old to capture
	Skipped    Status = "skipped" // we chose not to
	Refused    Status = "refused" // Twitch said no
	Failed     Status = "failed"  // Twitch never answered, or never finished
)

var statusProto = map[Status]clipperpb.ClipStatus{
	Creating:   clipperpb.ClipStatus_CLIP_STATUS_CREATING,
	Processing: clipperpb.ClipStatus_CLIP_STATUS_PROCESSING,
	Ready:      clipperpb.ClipStatus_CLIP_STATUS_READY,
	Missed:     clipperpb.ClipStatus_CLIP_STATUS_MISSED,
	Skipped:    clipperpb.ClipStatus_CLIP_STATUS_SKIPPED,
	Refused:    clipperpb.ClipStatus_CLIP_STATUS_REFUSED,
	Failed:     clipperpb.ClipStatus_CLIP_STATUS_FAILED,
}

// Clip is one moment and what became of it. The video itself stays on Twitch.
type Clip struct {
	ID        string `json:"id"` // <channel>-<unix second of the spike>
	Channel   string `json:"channel"`
	ChannelID string `json:"channel_id,omitempty"`

	Score    float64 `json:"score"`
	Rate     float64 `json:"rate"`
	Normal   float64 `json:"normal"`
	Chatters int     `json:"chatters"`
	TopWord  string  `json:"top_word,omitempty"`
	TopCount int     `json:"top_count,omitempty"`

	Status Status `json:"status"`
	Reason string `json:"reason,omitempty"`

	TwitchID     string   `json:"twitch_id,omitempty"`
	URL          string   `json:"url,omitempty"`
	EmbedURL     string   `json:"embed_url,omitempty"`
	ThumbnailURL string   `json:"thumbnail_url,omitempty"`
	Duration     float64  `json:"duration,omitempty"` // seconds
	Extras       []string `json:"extras,omitempty"`   // links to accidental copies

	// One time per hop, in order. ChatSentAt is Twitch's clock, the rest are ours.
	ChatSentAt     time.Time `json:"chat_sent_at,omitzero"`
	ChatReceivedAt time.Time `json:"chat_received_at,omitzero"`
	SpikeAt        time.Time `json:"spike_at"`
	DetectedAt     time.Time `json:"detected_at,omitzero"`
	AcceptedAt     time.Time `json:"accepted_at"`
	AskedAt        time.Time `json:"asked_at,omitzero"`   // first request to Twitch
	CreatedAt      time.Time `json:"created_at,omitzero"` // Twitch said yes
	ReadyAt        time.Time `json:"ready_at,omitzero"`

	// Unsure means a request got no clear answer, so Twitch may have made a clip we have no ID for.
	Unsure bool `json:"unsure,omitempty"`
}

func (c Clip) working() bool { return c.Status == Creating || c.Status == Processing }

// clipID identifies a moment, so the same spike reported twice is recognized.
func clipID(channel string, spike time.Time) string {
	return fmt.Sprintf("%s-%d", channel, spike.Unix())
}

func fromRequest(r *clipperpb.CreateClipRequest) Clip {
	spike := r.SpikeAt.AsTime()
	return Clip{
		ID:             clipID(r.ChannelLogin, spike),
		Channel:        r.ChannelLogin,
		ChannelID:      r.ChannelId,
		Score:          r.Score,
		Rate:           r.Rate,
		Normal:         r.Normal,
		Chatters:       int(r.Chatters),
		TopWord:        r.TopWord,
		TopCount:       int(r.TopCount),
		ChatSentAt:     goTime(r.ChatSentAt),
		ChatReceivedAt: goTime(r.ChatReceivedAt),
		SpikeAt:        spike,
		DetectedAt:     goTime(r.DetectedAt),
	}
}

func (c Clip) toProto() *clipperpb.Clip {
	return &clipperpb.Clip{
		Id: c.ID,
		Moment: &clipperpb.CreateClipRequest{
			ChannelLogin:   c.Channel,
			ChannelId:      c.ChannelID,
			SpikeAt:        protoTime(c.SpikeAt),
			Score:          c.Score,
			Rate:           c.Rate,
			Normal:         c.Normal,
			Chatters:       int32(c.Chatters),
			TopWord:        c.TopWord,
			TopCount:       int32(c.TopCount),
			ChatSentAt:     protoTime(c.ChatSentAt),
			ChatReceivedAt: protoTime(c.ChatReceivedAt),
			DetectedAt:     protoTime(c.DetectedAt),
		},
		Status:       statusProto[c.Status],
		Reason:       c.Reason,
		TwitchId:     c.TwitchID,
		Url:          c.URL,
		EmbedUrl:     c.EmbedURL,
		ThumbnailUrl: c.ThumbnailURL,
		Duration:     c.Duration,
		AcceptedAt:   protoTime(c.AcceptedAt),
		CreatedAt:    protoTime(c.CreatedAt),
		ReadyAt:      protoTime(c.ReadyAt),
	}
}

func goTime(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func protoTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}
