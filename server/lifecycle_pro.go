package server

import "github.com/Autumn-27/artex/agent"

// Pro-line background goroutine helper (cyberspace discovery retry / provider
// test). Tracks work on backgroundWG so Wait() drains it before the process
// exits; returns false when the server is already shutting down (ctx done).
func (s *Server) goBackground(fn func()) bool {
	if s == nil {
		return false
	}
	if s.ctx != nil {
		select {
		case <-s.ctx.Done():
			return false
		default:
		}
	}
	s.backgroundWG.Add(1)
	go func() {
		defer s.backgroundWG.Done()
		fn()
	}()
	return true
}

// Close cancels the server-owned context and waits for the background
// goroutines registered through goBackground. The Pro-line cyberspace code
// (and its tests) call it on teardown; BaaRai's normal shutdown path still uses
// Wait(ctx) from cmd/artex/main.go.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.lifecycleMu.Lock()
		s.closing = true
		s.lifecycleMu.Unlock()
		if s.cancel != nil {
			s.cancel()
		}
		s.chatMu.Lock()
		for _, cancel := range s.chatCancel {
			cancel(agent.AbortShutdown)
		}
		s.chatMu.Unlock()
		s.backgroundWG.Wait()
		if s.side != nil {
			<-s.side.done
		}
	})
}
