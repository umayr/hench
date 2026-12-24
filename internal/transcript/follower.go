package transcript

import (
	"encoding/json"
	"os"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/worker"
)

// Follower reads a turn's log into a transcript as they grow.
type Follower struct {
	Worker     *worker.Worker
	Turn       int
	Transcript Transcript
	Log        Tail
	Ended      bool
	Result     worker.Result
}

// NewFollower follows a turn, after the ones since first, which are over.
func NewFollower(w *worker.Worker, first, turn int) *Follower {
	f := &Follower{Worker: w, Turn: turn, Log: Tail{Path: w.Files(turn).Log}}
	for n := first; n <= turn; n++ {
		message, err := os.ReadFile(w.Files(n).Brief)
		if n > 1 {
			f.Transcript.NextTurn(n, string(message))
		} else if err == nil {
			f.Transcript.Tell("Brief", string(message))
		}
		if n < turn {
			log := Tail{Path: w.Files(n).Log}
			log.Each(f.Transcript.AddLine)
			log.Close()
		}
	}
	return f
}

// Poll reads what's new. It reports whether anything changed.
func (f *Follower) Poll() (bool, error) {
	if f.Ended {
		return false, nil
	}
	// Asked first, so that everything written before the end is read below.
	r, err := f.Worker.Status(f.Turn)
	if err != nil {
		return false, err
	}
	changed := f.Log.Each(f.Transcript.AddLine)
	if r.State != worker.Running {
		f.Ended, f.Result = true, r
		f.Transcript.End()
	}
	return f.Ended || changed, nil
}

// Next goes on with the worker's next turn.
func (f *Follower) Next(w *worker.Worker) {
	f.Log.Close()
	message, _ := os.ReadFile(w.Files(w.Turn).Brief)
	f.Transcript.NextTurn(w.Turn, string(message))
	f.Worker, f.Turn, f.Log = w, w.Turn, Tail{Path: w.Files(w.Turn).Log}
	f.Ended, f.Result = false, worker.Result{}
}

// Watch reads what the worker does in its current turn, and when, as its log grows.
type Watch struct {
	Transcript  Transcript
	Log         Tail
	First, Last int64 // When the first and last update came.
	Began       map[*Item]int64
}

// NewWatch watches the turn the worker is in now.
func NewWatch(w *worker.Worker) *Watch {
	return &Watch{Log: Tail{Path: w.Files(w.Turn).Log}, Began: map[*Item]int64{}}
}

// Read takes in what the log got since the last time.
func (s *Watch) Read() {
	s.Log.Each(func(line []byte) {
		var n acp.Notification
		if json.Unmarshal(line, &n) != nil {
			return
		}
		s.Transcript.Add(n.Params.Update)
		if n.Params.Meta != nil {
			s.Last = n.Params.Meta.At
		}
		if s.First == 0 {
			s.First = s.Last
		}
		if call := s.Transcript.latest; call != nil && s.Began[call] == 0 {
			s.Began[call] = s.Last
		}
	})
}
