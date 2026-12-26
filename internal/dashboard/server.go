// Package dashboard is the only service the browser talks to. It answers questions over Twirp and
// pushes live events over SSE.
package dashboard

import (
	"context"
	"net/http"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/dashboardpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	checkEvery   = 2 * time.Second
	checkTimeout = 1500 * time.Millisecond
)

// Server implements dashboardpb.DashboardService and serves /events.
type Server struct {
	clips  clipperpb.ClipperService
	hub    *hub
	board  *board
	mu     sync.Mutex
	status *dashboardpb.Status
}

// NewServer uses clips to look up past clips. replay is the day being replayed, or "".
func NewServer(clips clipperpb.ClipperService, replay string) *Server {
	return &Server{clips: clips, hub: newHub(), board: newBoard(), status: &dashboardpb.Status{Replay: replay}}
}

// Events is the live feed: "readings", "clip", "status", and "resync" when a page should ask for the
// current state again because announcements may have been missed.
func (s *Server) Events() http.Handler { return s.hub }

// Readings takes in one scored second.
func (s *Server) Readings(r *hypepb.Readings) {
	s.board.add(r)
	s.hub.send("readings", r)
}

// Clip takes in a clip's new state.
func (s *Server) Clip(c *clipperpb.Clip) { s.hub.send("clip", c) }

// Resync tells open pages that they may have missed something.
func (s *Server) Resync() { s.hub.send("resync", nil) }

// Reset forgets all readings, for a replay starting over.
func (s *Server) Reset() {
	s.board.reset()
	s.Resync()
}

// Close disconnects every page.
func (s *Server) Close() { s.hub.close() }

func (s *Server) GetChannels(context.Context, *dashboardpb.GetChannelsRequest) (*dashboardpb.GetChannelsResponse, error) {
	return s.board.snapshot(time.Now()), nil
}

func (s *Server) ListClips(ctx context.Context, r *clipperpb.ListClipsRequest) (*clipperpb.ListClipsResponse, error) {
	return s.clips.ListClips(ctx, r)
}

func (s *Server) GetStatus(context.Context, *dashboardpb.GetStatusRequest) (*dashboardpb.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, nil
}

// Checks ask whether a part of the system is working. A nil check counts as working.
type Checks struct {
	Hype, Redis, Clipper func(context.Context) error
}

// Watch keeps the status current until ctx ends.
func (s *Server) Watch(ctx context.Context, c Checks) {
	for {
		s.check(ctx, c)
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkEvery):
		}
	}
}

func (s *Server) check(ctx context.Context, c Checks) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	next := &dashboardpb.Status{Ingest: s.board.flowing(time.Now()), Replay: s.status.Replay}
	var wg sync.WaitGroup
	for _, x := range []struct {
		up  *bool
		ask func(context.Context) error
	}{{&next.Hype, c.Hype}, {&next.Redis, c.Redis}, {&next.Clipper, c.Clipper}} {
		wg.Go(func() { *x.up = x.ask == nil || x.ask(ctx) == nil })
	}
	wg.Wait()

	s.mu.Lock()
	last := s.status
	s.status = next
	s.mu.Unlock()
	if proto.Equal(last, next) {
		return
	}
	s.hub.send("status", next)
	if next.Clipper && !last.Clipper {
		s.Resync() // the clip list couldn't be read until now
	}
}
