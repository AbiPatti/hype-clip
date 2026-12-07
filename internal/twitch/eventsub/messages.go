package eventsub

import (
	"encoding/json"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// envelope is the outer shape of every EventSub WebSocket message.
// https://dev.twitch.tv/docs/eventsub/websocket-reference/
type envelope struct {
	Metadata struct {
		MessageID        string    `json:"message_id"`
		MessageType      string    `json:"message_type"`
		MessageTimestamp time.Time `json:"message_timestamp"`
		SubscriptionType string    `json:"subscription_type"`
	} `json:"metadata"`
	Payload struct {
		Session      *session        `json:"session"`
		Subscription *subscription   `json:"subscription"`
		Event        json.RawMessage `json:"event"`
	} `json:"payload"`
}

type session struct {
	ID                      string `json:"id"`
	Status                  string `json:"status"`
	KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
	ReconnectURL            string `json:"reconnect_url"`
}

// keepalive is how long Twitch may stay silent before the connection should be considered dead.
func (s *session) keepalive() time.Duration {
	if s.KeepaliveTimeoutSeconds <= 0 {
		return 10 * time.Second
	}
	return time.Duration(s.KeepaliveTimeoutSeconds) * time.Second
}

type subscription struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

// chatEvent is the channel.chat.message payload, trimmed to the fields HypeClip uses.
type chatEvent struct {
	BroadcasterUserID    string `json:"broadcaster_user_id"`
	BroadcasterUserLogin string `json:"broadcaster_user_login"`
	ChatterUserID        string `json:"chatter_user_id"`
	ChatterUserLogin     string `json:"chatter_user_login"`
	ChatterUserName      string `json:"chatter_user_name"`
	MessageID            string `json:"message_id"`
	Color                string `json:"color"`
	Message              struct {
		Text      string `json:"text"`
		Fragments []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Emote *struct {
				ID string `json:"id"`
			} `json:"emote"`
		} `json:"fragments"`
	} `json:"message"`
}

func (e *chatEvent) toMessage(sentAt, receivedAt time.Time) chat.Message {
	m := chat.Message{
		ID:           e.MessageID,
		ChannelID:    e.BroadcasterUserID,
		ChannelLogin: e.BroadcasterUserLogin,
		UserID:       e.ChatterUserID,
		UserLogin:    e.ChatterUserLogin,
		UserName:     e.ChatterUserName,
		Color:        e.Color,
		Text:         e.Message.Text,
		SentAt:       sentAt,
		ReceivedAt:   receivedAt,
	}
	for _, f := range e.Message.Fragments {
		if f.Type == "emote" && f.Emote != nil {
			m.Emotes = append(m.Emotes, chat.Emote{ID: f.Emote.ID, Name: f.Text})
		}
	}
	return m
}
