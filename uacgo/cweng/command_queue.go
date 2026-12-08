package cweng

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"uacgo/capwap"
	"uacgo/internal/eventlog"
)

// CommandTicket separates submission from delivery or AP acknowledgement. Firmware
// serv_packet_send queues an immutable packet; business policies must not
// wait for one AP's ACK before issuing another AP's command.
type CommandTicket struct {
	ID        uint64
	done      chan struct{}
	result    CommandResult
	err       error
	mu        sync.Mutex
	finished  bool
	callbacks []func(CommandResult, error)
}

// OnComplete follows the session-owned operation even when a caller's Wait
// timed out. Callbacks run without Engine/session/queue locks held.
func (t *CommandTicket) OnComplete(fn func(CommandResult, error)) {
	t.mu.Lock()
	if !t.finished {
		t.callbacks = append(t.callbacks, fn)
		t.mu.Unlock()
		return
	}
	result, err := t.result, t.err
	t.mu.Unlock()
	fn(result, err)
}

func (t *CommandTicket) finish() {
	t.mu.Lock()
	t.finished = true
	callbacks := t.callbacks
	t.callbacks = nil
	t.mu.Unlock()
	for _, fn := range callbacks {
		fn(t.result, t.err)
	}
	close(t.done)
}

func (t *CommandTicket) Wait(ctx context.Context) (CommandResult, error) {
	select {
	case <-t.done:
		return t.result, t.err
	case <-ctx.Done():
		return CommandResult{}, ctx.Err()
	}
}

type queuedCommand struct {
	session      *Session
	ctx          context.Context
	packet       *capwap.ParsedPacket
	ticket       *CommandTicket
	reply        bool
	build        func() ([]CommandRequest, bool, error)
	rejections   error
	continuation bool
}

// CommandRequest is one packet constructed by a deferred native producer.
type CommandRequest struct {
	Type       uint32
	Elements   []capwap.Element
	OnComplete func(CommandResult, error) // Actual packet result, outside queue/session locks.
}

// QueueBuildAP models serv_user_defined_packet_send: the callback executes at
// the transport FIFO head, without engine/session locks, and reads current DB
// state then. Returning again keeps draining the session-owned producer
// after its packets complete, regardless of the observer deadline. The initial
// callback appends a type3 continuation before waiting for ACKs. A resumed
// continuation retains its position while inserting the next packet group
// before itself, as ac_msg_handle does.
// An empty group with again=true models native return3: release the current
// continuation position and repost the producer after already queued work.
// Ordinary QueueAP packets retain their immutable submission bytes.
func (e *Engine) QueueBuildAP(ctx context.Context, ap APStatus, build func() ([]CommandRequest, bool, error)) (*CommandTicket, error) {
	s := ap.liveSession
	if s == nil || !s.Created.Equal(ap.ConnectedAt) {
		return nil, errors.New("AP snapshot has no matching live session")
	}
	if build == nil {
		return nil, errors.New("missing packet builder")
	}
	p, _ := capwap.NewParsedPacket(capwap.MsgIe1)
	return e.enqueuePacket(PinAP(ctx, ap), s, p, true, build)
}

type commandQueue struct {
	jobs []queuedCommand
	wake chan struct{}
}

// QueueAP uses the live reference captured with an APStatus. It takes no
// session lock, so event callbacks may submit responses to their own AP.
// The worker rechecks identity, RUN state and the pinned session before send.
func (e *Engine) QueueAP(ctx context.Context, ap APStatus, kind uint32, elements []capwap.Element) (*CommandTicket, error) {
	return e.queueAP(ctx, ap, kind, elements, true)
}

// QueueSendAP mirrors serv_packet_send(..., 0). It shares the immutable FIFO
// with requests, but completes after sending once without an ACK waiter.
// Like QueueAP, it is safe inside a callback holding the AP session lock.
func (e *Engine) QueueSendAP(ctx context.Context, ap APStatus, kind uint32, elements []capwap.Element) (*CommandTicket, error) {
	return e.queueAP(ctx, ap, kind, elements, false)
}

func (e *Engine) queueAP(ctx context.Context, ap APStatus, kind uint32, elements []capwap.Element, reply bool) (*CommandTicket, error) {
	s := ap.liveSession
	if s == nil || !s.Created.Equal(ap.ConnectedAt) {
		return nil, errors.New("AP snapshot has no matching live session")
	}
	if kind%2 == 0 || !(kind == 7 || kind == 15 || kind == 17 || kind == 21 || kind == 23 || kind == 25 || kind == capwap.MsgIe1) {
		return nil, fmt.Errorf("unsupported AC request type %d", kind)
	}
	p, err := capwap.NewParsedPacket(kind)
	if err != nil {
		return nil, err
	}
	return e.queuePacket(PinAP(ctx, ap), s, p, elements, reply)
}
func (e *Engine) queueOnSession(ctx context.Context, s *Session, p *capwap.ParsedPacket, elements []capwap.Element) (*CommandTicket, error) {
	return e.queuePacket(ctx, s, p, elements, true)
}
func (e *Engine) queuePacket(ctx context.Context, s *Session, p *capwap.ParsedPacket, elements []capwap.Element, reply bool) (*CommandTicket, error) {
	p.Elements = append([]capwap.Element{}, elements...)
	for i := range p.Elements {
		p.Elements[i].Value = append([]byte{}, p.Elements[i].Value...)
	}
	return e.enqueuePacket(ctx, s, p, reply, nil)
}
func (e *Engine) enqueuePacket(ctx context.Context, s *Session, p *capwap.ParsedPacket, reply bool, build func() ([]CommandRequest, bool, error)) (*CommandTicket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-s.closed:
		return nil, errors.New("AP session closed")
	default:
	}
	root := s.transportRoot()
	select {
	case <-root.closed:
		return nil, errors.New("AP transport closed")
	default:
	}
	ticket := &CommandTicket{ID: e.commandID.Add(1), done: make(chan struct{})}
	e.outboundMu.Lock()
	if s.databaseDeleted.Load() && p.Control.MsgType != MsgReset {
		e.outboundMu.Unlock()
		return nil, errors.New("AP database entry deleted")
	}
	if e.outbound == nil {
		e.outbound = map[*Session]*commandQueue{}
	}
	q := e.outbound[root]
	if limit := e.queueLimit(); q != nil && len(q.jobs) >= limit {
		e.outboundMu.Unlock()
		return nil, errors.New("AP command queue is full")
	}
	if q == nil {
		q = &commandQueue{wake: make(chan struct{}, 1)}
		e.outbound[root] = q
		go e.runCommandQueue(root, q)
	}
	if e.Events.Enabled() {
		ctx = eventlog.With(ctx, "command_id", ticket.ID, "ap_id", sessionID(s), "session", s.Created, "message_type", p.Control.MsgType)
		e.Events.Context(ctx, "command.queued", "queue_depth", len(q.jobs)+1, "expect_reply", reply, "elements", elementSummary(p.Elements))
	}
	// An accepted serv_packet_send belongs to the CAP session. A caller
	// timing out stops waiting, not the ACK/retry lifecycle or FIFO item.
	q.jobs = append(q.jobs, queuedCommand{session: s, ctx: context.WithoutCancel(ctx), packet: p, ticket: ticket, reply: reply, build: build})
	select {
	case q.wake <- struct{}{}:
	default:
	}
	e.outboundMu.Unlock()
	return ticket, nil
}
func (e *Engine) runCommandQueue(root *Session, q *commandQueue) {
	for {
		e.outboundMu.Lock()
		select {
		case <-root.closed:
			delete(e.outbound, root)
			pending := q.jobs
			q.jobs = nil
			e.outboundMu.Unlock()
			for _, job := range pending {
				job.ticket.err = errors.New("AP transport closed")
				e.Events.Context(job.ctx, "command.completed", "outcome", "failed", "error", job.ticket.err.Error())
				job.ticket.finish()
			}
			return
		default:
		}
		if len(q.jobs) == 0 {
			e.outboundMu.Unlock()
			select {
			case <-root.closed:
			case <-q.wake:
			}
			continue
		}
		job := q.jobs[0]
		q.jobs[0] = queuedCommand{}
		q.jobs = q.jobs[1:]
		e.outboundMu.Unlock()
		if job.build != nil {
			if job.ticket.result.Status == "" {
				job.ticket.result.Status = "skipped"
			}
			requests, again, err := job.build()
			job.ticket.err = err
			if err == nil && again && len(requests) == 0 {
				job.continuation = false
				e.outboundMu.Lock()
				q.jobs = append(q.jobs, job)
				e.outboundMu.Unlock()
				continue
			}
			// Reserve the native type3 node before ACK wait. Initial dispatch
			// appends it; ac_msg_handle resumes it in place, inserting new
			// packets before the same node rather than moving it to the tail.
			reserved := job.ticket.err == nil && again
			if reserved {
				e.outboundMu.Lock()
				next := job
				next.continuation = true
				if job.continuation {
					q.jobs = append([]queuedCommand{next}, q.jobs...)
				} else {
					q.jobs = append(q.jobs, next)
				}
				e.outboundMu.Unlock()
			}
			for _, request := range requests {
				if job.ticket.err != nil {
					break
				}
				if request.Type%2 == 0 || !(request.Type == 7 || request.Type == 15 || request.Type == 17 || request.Type == 21 || request.Type == 23 || request.Type == 25 || request.Type == capwap.MsgIe1) {
					job.ticket.err = fmt.Errorf("unsupported AC request type %d", request.Type)
					break
				}
				packet, err := capwap.NewParsedPacket(request.Type)
				if err != nil {
					job.ticket.err = err
					break
				}
				packet.Elements = request.Elements
				job.packet = packet
				job.ticket.result, job.ticket.err = e.executeOnSession(job.ctx, job.session, packet, request.Elements)
				if request.OnComplete != nil {
					request.OnComplete(job.ticket.result, job.ticket.err)
				}
				if IsCommandRejection(job.ticket.err) {
					// serv_mngr_handle ignores listener return values, and a
					// matched negative response advances the original wait-list.
					job.rejections = errors.Join(job.rejections, job.ticket.err)
					job.ticket.err = nil
				}
			}
			if reserved {
				e.outboundMu.Lock()
				for i := range q.jobs {
					if q.jobs[i].ticket != job.ticket {
						continue
					}
					if job.ticket.err == nil {
						q.jobs[i].rejections = job.rejections
					} else {
						q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
					}
					break
				}
				e.outboundMu.Unlock()
				if job.ticket.err == nil {
					continue
				}
			}
		} else if job.reply {
			job.ticket.result, job.ticket.err = e.executeOnSession(job.ctx, job.session, job.packet, job.packet.Elements)
		} else {
			job.ticket.err = e.sendOnSession(job.ctx, job.session, job.packet, job.packet.Elements)
			job.ticket.result = CommandResult{Status: "sent", Type: job.packet.Control.MsgType, Sequence: job.packet.Control.SeqNum}
		}
		job.ticket.err = errors.Join(job.rejections, job.ticket.err)
		outcome := job.ticket.result.Status
		if job.ticket.err != nil {
			outcome = "failed"
		}
		e.Events.Context(job.ctx, "command.completed", "outcome", outcome, "request_sequence", job.packet.Control.SeqNum, "response_sequence", job.ticket.result.Sequence, "result_code", job.ticket.result.Result, "error", errorText(job.ticket.err))
		job.ticket.finish()
	}
}
