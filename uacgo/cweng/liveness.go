package cweng

import (
	"context"
	"fmt"
)

type echoIntervalUpdate struct {
	seconds uint8
	ticket  *CommandTicket
}

// QueueEchoInterval mirrors serv_timer_set's independent manager event. It
// must not sit behind the packet ACK FIFO or take the session mutex while a
// caller owns the management DB lock. The original event changes only d0:
// it neither clears missed echoes nor restarts the currently armed timer.
func (e *Engine) QueueEchoInterval(ctx context.Context, ap APStatus, seconds uint8) (*CommandTicket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := ap.liveSession
	if s == nil || !s.Created.Equal(ap.ConnectedAt) {
		return nil, fmt.Errorf("AP snapshot has no matching live session")
	}
	s.echoUpdatesMu.Lock()
	defer s.echoUpdatesMu.Unlock()
	select {
	case <-s.closed:
		return nil, fmt.Errorf("AP session closed")
	default:
	}
	ticket := &CommandTicket{ID: e.commandID.Add(1), done: make(chan struct{})}
	s.echoUpdates = append(s.echoUpdates, echoIntervalUpdate{seconds: seconds, ticket: ticket})
	if !s.echoUpdating {
		s.echoUpdating = true
		go s.runEchoIntervalUpdates()
	}
	return ticket, nil
}

func (s *Session) runEchoIntervalUpdates() {
	for {
		s.echoUpdatesMu.Lock()
		if len(s.echoUpdates) == 0 {
			s.echoUpdating = false
			s.echoUpdatesMu.Unlock()
			return
		}
		update := s.echoUpdates[0]
		s.echoUpdates[0] = echoIntervalUpdate{}
		s.echoUpdates = s.echoUpdates[1:]
		s.echoUpdatesMu.Unlock()
		s.mu.Lock()
		if s.dead {
			update.ticket.err = fmt.Errorf("AP session closed")
		} else {
			s.EchoInterval = int(update.seconds)
			update.ticket.result.Status = "applied"
		}
		s.mu.Unlock()
		update.ticket.finish()
	}
}
