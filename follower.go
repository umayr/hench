package main

import (
	"encoding/json"
	"os"

	"github.com/umayr/hench/internal/acp"
)

// follower reads a turn's log into a transcript as they grow.
type follower struct {
	worker     *worker
	turn       int
	transcript transcript
	log        tail
	ended      bool
	result     result
}

// NewFollower follows a turn, after the ones since first, which are over.
func NewFollower(w *worker, first, turn int) *follower {
	f := &follower{worker: w, turn: turn, log: tail{path: w.files(turn).log}}
	for n := first; n <= turn; n++ {
		message, err := os.ReadFile(w.files(n).brief)
		if n > 1 {
			f.transcript.nextTurn(n, string(message))
		} else if err == nil {
			f.transcript.tell("Brief", string(message))
		}
		if n < turn {
			log := tail{path: w.files(n).log}
			log.each(f.transcript.addLine)
			_ = log.file.Close()
		}
	}
	return f
}

// poll reads what's new. It reports whether anything changed.
func (f *follower) poll() (bool, error) {
	if f.ended {
		return false, nil
	}
	// Asked first, so that everything written before the end is read below.
	r, err := f.worker.status(f.turn)
	if err != nil {
		return false, err
	}
	changed := f.log.each(f.transcript.addLine)
	if r.State != Running {
		f.ended, f.result = true, r
		f.transcript.end()
	}
	return f.ended || changed, nil
}

// next goes on with the worker's next turn.
func (f *follower) next(w *worker) {
	_ = f.log.file.Close()
	message, _ := os.ReadFile(w.files(w.Turn).brief)
	f.transcript.nextTurn(w.Turn, string(message))
	f.worker, f.turn, f.log = w, w.Turn, tail{path: w.files(w.Turn).log}
	f.ended, f.result = false, result{}
}

// watch reads what the worker does in its current turn, and when, as its log grows.
type watch struct {
	transcript  transcript
	log         tail
	first, last int64 // When the first and last update came.
	began       map[*item]int64
}

func NewWatch(w *worker) *watch {
	return &watch{log: tail{path: w.files(w.Turn).log}, began: map[*item]int64{}}
}

func (s *watch) read() {
	s.log.each(func(line []byte) {
		var n acp.Notification
		if json.Unmarshal(line, &n) != nil {
			return
		}
		s.transcript.add(n.Params.Update)
		if n.Params.Meta != nil {
			s.last = n.Params.Meta.At
		}
		if s.first == 0 {
			s.first = s.last
		}
		if call := s.transcript.latest; call != nil && s.began[call] == 0 {
			s.began[call] = s.last
		}
	})
}
