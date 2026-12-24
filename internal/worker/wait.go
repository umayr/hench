package worker

import "time"

// How often files are looked at while waiting. Each look is a few system calls.
const PollEvery = 250 * time.Millisecond

// settle waits for the current turn to end, up to limit unless that's negative.
func (w *Worker) settle(limit time.Duration) (Result, error) {
	results, err := Settle([]*Worker{w}, limit, false)
	if err != nil {
		return Result{}, err
	}
	return results[0], nil
}

// Settle waits until all the workers' turns have ended, or any of them, up to limit
// unless that's negative.
func Settle(all []*Worker, limit time.Duration, anyWillDo bool) ([]Result, error) {
	deadline := time.Now().Add(limit)
	results := make([]Result, len(all))
	for {
		ended := 0
		for i, w := range all {
			if !results[i].Ended() || results[i].State == "" {
				var err error
				if results[i], err = w.Status(w.Turn); err != nil {
					return nil, err
				}
			}
			if results[i].Ended() {
				ended++
			}
		}
		if ended == len(all) || anyWillDo && ended > 0 {
			return results, nil
		}
		pause := PollEvery
		if limit >= 0 {
			if pause = min(pause, time.Until(deadline)); pause <= 0 {
				return results, nil
			}
		}
		time.Sleep(pause)
	}
}
