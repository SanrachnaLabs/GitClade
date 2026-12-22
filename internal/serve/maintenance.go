package serve

import (
	"context"
	"fmt"
	"sync"
)

// Automatic maintenance after a push. The client has its answer only once the
// handler returns, and a repack can take long, so it runs outside the request:
// it holds no request slot and is not held to --request-timeout.

// maintenance is the state of the one background run a server may have.
type maintenance struct {
	mu sync.Mutex
	// running is set while a run is on; again when a push moved a ref during
	// it, so one more check is due; closed once the server is shutting down.
	running, again, closed bool
	wg                     sync.WaitGroup
}

// Wait returns when no run is on.
func (m *maintenance) Wait() { m.wg.Wait() }

// close lets no new run start.
func (m *maintenance) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
}

// next says whether the run that just ended has to check once more.
func (m *maintenance) next() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = m.again && !m.closed
	m.again = false
	return m.running
}

// startMaintenance checks the store in the background. During a run, any number
// of pushes leave one more check behind, not one each.
func (s *Server) startMaintenance() {
	m := &s.maintenance
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.closed:
	case m.running:
		m.again = true
	default:
		m.running = true
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			for {
				s.runMaintenance()
				if !m.next() {
					return
				}
			}
		}()
	}
}

// runMaintenance is one check. Whatever goes wrong, a panic included, is a log
// event: it must not take the server down.
func (s *Server) runMaintenance() {
	defer func() {
		if p := recover(); p != nil {
			s.event("maintenance", map[string]any{"note": fmt.Sprintf("automatic maintenance failed: %v", p)})
		}
	}()
	if note := s.maintain(s.base); note != "" {
		s.event("maintenance", map[string]any{"note": note})
	}
}

// endMaintenance lets a running maintenance finish until grace is over, then
// cancels it, and returns only when it has ended: nothing may still be using
// the store once Serve has returned.
func (s *Server) endMaintenance(grace context.Context) {
	s.maintenance.close()
	ended := make(chan struct{})
	go func() {
		s.maintenance.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-grace.Done():
		s.stop()
		<-ended
	}
}
