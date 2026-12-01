package aifs

import (
	"context"
	"sync"
)

// StreamCompleter is implemented by backends that can deliver a reply
// piece by piece. emit is called with each piece as it arrives; the full
// reply is also returned.
type StreamCompleter interface {
	CompleteStream(ctx context.Context, model string, msgs []Message, emit func(chunk string)) (string, error)
}

// replyStream is one reply in progress (or finished): a growing buffer
// that readers can follow, like tail -f on a file that will end.
type replyStream struct {
	mu   sync.Mutex
	cond *sync.Cond
	buf  []byte
	done bool
	err  error
}

func newReplyStream() *replyStream {
	r := &replyStream{}
	r.cond = sync.NewCond(&r.mu)
	return r
}

func (r *replyStream) append(chunk string) {
	r.mu.Lock()
	r.buf = append(r.buf, chunk...)
	r.mu.Unlock()
	r.cond.Broadcast()
}

func (r *replyStream) finish(err error) {
	r.mu.Lock()
	if err == nil && len(r.buf) > 0 && r.buf[len(r.buf)-1] != '\n' {
		r.buf = append(r.buf, '\n')
	}
	r.done, r.err = true, err
	r.mu.Unlock()
	r.cond.Broadcast()
}

// ReadAt blocks until there is data at offset or the reply has ended. At
// the end it returns no data, and the reply's error if it failed, so a
// reader never mistakes a failed reply for a complete one.
func (r *replyStream) ReadAt(offset uint64, count uint32) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for uint64(len(r.buf)) <= offset && !r.done {
		r.cond.Wait()
	}
	if uint64(len(r.buf)) <= offset {
		return nil, r.err
	}
	data := r.buf[offset:]
	if uint64(len(data)) > uint64(count) {
		data = data[:count]
	}
	return append([]byte(nil), data...), nil
}

// AskStream starts an exchange and returns at once. The reply can be
// followed through the returned stream while it is produced; the history
// is updated when it completes, exactly as with Ask.
func (s *Server) AskStream(sess *Session, query string) (*replyStream, error) {
	if s.completer() == nil {
		return nil, ErrNoBackend
	}
	stream := newReplyStream()
	sess.mu.Lock()
	sess.stream = stream
	sess.mu.Unlock()
	go func() {
		_, err := s.ask(context.Background(), sess, query, stream.append)
		stream.finish(err)
	}()
	return stream, nil
}

func (s *Session) currentStream() *replyStream {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stream
}
