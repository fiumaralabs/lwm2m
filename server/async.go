package server

import (
	"context"
	"errors"
)

// ErrAsyncFull means the server has reached its asynchronous request limit.
var ErrAsyncFull = errors.New("server: asynchronous request limit reached")

// AsyncLimitError reports the configured maximum concurrent requests.
type AsyncLimitError struct{ Limit int }

func (e *AsyncLimitError) Error() string { return ErrAsyncFull.Error() }
func (e *AsyncLimitError) Unwrap() error { return ErrAsyncFull }

// ErrServerClosed means the server no longer accepts asynchronous requests.
var ErrServerClosed = errors.New("server: closed")

// AsyncResult is the single outcome of an asynchronous downlink.
type AsyncResult struct {
	Response *Response
	Err      error
}

// AsyncStats returns the current in-flight count and cumulative limit rejections.
func (s *Server) AsyncStats() (int, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asyncPending, s.asyncRejections
}

// Async starts one typed downlink for ep and returns a buffered channel that
// receives exactly one result and then closes, even if nobody reads it. It pins
// delivery to the current registration, so a handover drops queued work.
// The operation must call a Server downlink method for ep with the supplied
// context and must return when that context is canceled. It must not call Close.
// OnQueued and transport Peer implementations must also honor their contracts.
// A full limit or closed server is reported immediately without starting work.
func (s *Server) Async(ctx context.Context, ep string, operation func(context.Context) (*Response, error)) (<-chan AsyncResult, error) {
	reg, err := s.lookup(ep)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrServerClosed
	}
	if s.asyncPending >= s.cfg.AsyncLimit {
		s.asyncRejections++
		s.mu.Unlock()
		return nil, &AsyncLimitError{Limit: s.cfg.AsyncLimit}
	}
	s.asyncPending++
	s.wg.Add(1)
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(WithRegistration(ctx, reg.ID))
	stop := context.AfterFunc(s.asyncCtx, cancel)
	result := make(chan AsyncResult, 1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		defer stop()
		response, err := operation(ctx)
		s.mu.Lock()
		s.asyncPending--
		s.mu.Unlock()
		result <- AsyncResult{Response: response, Err: err}
		close(result)
	}()
	return result, nil
}
