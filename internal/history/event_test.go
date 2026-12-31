package history

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseRejectsWhatStorageCannotKeep(t *testing.T) {
	good := Event{Version: Version, ID: "xqc-1", Channel: "xqc", SpikeAt: time.Unix(1, 0)}
	for name, change := range map[string]func(*Event){
		"":        func(*Event) {},
		"version": func(e *Event) { e.Version = 2 },
		"id":      func(e *Event) { e.ID = "" },
		"channel": func(e *Event) { e.Channel = "" },
		"time":    func(e *Event) { e.SpikeAt = time.Time{} },
	} {
		e := good
		change(&e)
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(data); (err != nil) != (name != "") {
			t.Errorf("%q: err = %v", name, err)
		}
	}
	for _, data := range []string{"", "{", "null", "[]"} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%q was accepted", data)
		}
	}
}

func TestMomentSortsByTimeInAnyZone(t *testing.T) {
	early := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	a := Event{ID: "z", SpikeAt: early}.Moment()
	b := Event{ID: "a", SpikeAt: early.Add(time.Second)}.Moment()
	if a >= b {
		t.Errorf("%s should sort before %s", a, b)
	}
	if local := (Event{ID: "z", SpikeAt: early.In(time.FixedZone("", -5*3600))}).Moment(); local != a {
		t.Errorf("the zone changed the key: %s, %s", local, a)
	}
}
