package emotes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

func TestLoadAndTag(t *testing.T) {
	bodies := map[string]string{
		"/v3/emote-sets/global":     `{"emotes":[{"id":"g1","name":"EZ"}]}`,
		"/v3/users/twitch/42":       `{"emote_set":{"emotes":[{"id":"c1","name":"Sadge"}]}}`,
		"/3/cached/emotes/global":   `[{"id":"b1","code":"monkaS"}]`,
		"/3/cached/users/twitch/42": `{"channelEmotes":[],"sharedEmotes":[{"id":"b2","code":"KEKW"}]}`,
		"/v1/set/global":            `{"sets":{"3":{"emoticons":[{"id":9,"name":"ZreknarF"}]}}}`,
		// /v1/room/id/42 is missing: a channel without FFZ answers 404, which isn't an error
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()

	local := append([]provider(nil), providers...)
	for i := range local {
		local[i].base = srv.URL
	}
	set, err := load(context.Background(), "42", local)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) != 5 || set["KEKW"] != "bttv:b2" || set["ZreknarF"] != "ffz:9" {
		t.Fatalf("set = %v", set)
	}

	m := chat.Message{Text: "that was KEKW not kekw Sadge"}
	set.Tag(&m)
	if len(m.Emotes) != 2 {
		t.Errorf("emotes = %v, want KEKW and Sadge", m.Emotes)
	}
}
