// Package dashboard is the only service the browser talks to. It answers questions over Twirp and
// pushes live events over SSE.
package dashboard

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/twitchtv/twirp"
	"google.golang.org/protobuf/proto"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/dashboardpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

const (
	checkEvery   = 2 * time.Second
	checkTimeout = 1500 * time.Millisecond
)

// Server implements dashboardpb.DashboardService and serves /events.
type Server struct {
	clips   clipperpb.ClipperService
	ingest  ingestpb.IngestService // nil during a replay
	hub     *hub
	board   *board
	mu      sync.Mutex
	status  *dashboardpb.Status
	recheck chan struct{} // cuts the wait for the next check short
}

// NewServer uses clips to look up past clips and ingest to change channels. replay is the day being replayed, or "".
func NewServer(clips clipperpb.ClipperService, ingest ingestpb.IngestService, replay string) *Server {
	return &Server{clips: clips, ingest: ingest, hub: newHub(), board: newBoard(), status: &dashboardpb.Status{Replay: replay}, recheck: make(chan struct{}, 1)}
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

func (s *Server) SetChannels(ctx context.Context, r *ingestpb.SetChannelsRequest) (*ingestpb.Watching, error) {
	if s.ingest == nil {
		return nil, twirp.FailedPrecondition.Error("a replay plays the channels that were recorded")
	}
	w, err := s.ingest.SetChannels(ctx, r)
	var te twirp.Error
	if errors.As(err, &te) && te.Code() == twirp.Internal {
		return nil, twirp.Unavailable.Error("ingest can't be reached")
	}
	if err == nil {
		select {
		case s.recheck <- struct{}{}:
		default:
		}
	}
	return w, err
}

// Checks ask whether a part of the system is working. A nil check counts as working.
type Checks struct {
	Hype, Redis func(context.Context) error
	// Ingest and Clipper also say what they are doing.
	Ingest  func(context.Context) (*ingestpb.Watching, error)
	Clipper func(context.Context) (dryRun bool, err error)
}

// Watch keeps the status current until ctx ends.
func (s *Server) Watch(ctx context.Context, c Checks) {
	for {
		s.check(ctx, c)
		select {
		case <-ctx.Done():
			return
		case <-s.recheck:
		case <-time.After(checkEvery):
		}
	}
}

func (s *Server) check(ctx context.Context, c Checks) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	next := &dashboardpb.Status{Replay: s.status.Replay}
	var watching *ingestpb.Watching
	var wg sync.WaitGroup
	wg.Go(func() { next.Hype = c.Hype == nil || c.Hype(ctx) == nil })
	wg.Go(func() { next.Redis = c.Redis == nil || c.Redis(ctx) == nil })
	wg.Go(func() {
		dry, err := c.Clipper(ctx)
		next.Clipper, next.Practice = err == nil, err == nil && dry
	})
	wg.Go(func() {
		w, err := c.Ingest(ctx)
		if err == nil {
			watching = w
			next.Ingest, next.Watching, next.Problem = true, w.Channels, w.Problem
		}
	})
	wg.Wait()

	s.mu.Lock()
	last := s.status
	s.status = next
	s.mu.Unlock()
	if !proto.Equal(last, next) {
		s.hub.send("status", next)
	}
	// Channels nobody watches any more leave the page. If ingest is only unreachable they stay.
	dropped := watching != nil && s.board.only(watching.Channels)
	if dropped || next.Clipper && !last.Clipper { // or the clip list couldn't be read until now
		s.Resync()
	}
}
