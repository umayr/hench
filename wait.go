package main

import "time"

// How often files are looked at while waiting. Each look is a few system calls.
const pollEvery = 250 * time.Millisecond

// settle waits for the current turn to end, up to limit unless that's negative.
func (w *worker) settle(limit time.Duration) (result, error) {
	results, err := settle([]*worker{w}, limit, false)
	if err != nil {
		return result{}, err
	}
	return results[0], nil
}

// settle waits until all the workers' turns have ended, or any of them, up to limit
// unless that's negative.
func settle(all []*worker, limit time.Duration, anyWillDo bool) ([]result, error) {
	deadline := time.Now().Add(limit)
	results := make([]result, len(all))
	for {
		ended := 0
		for i, w := range all {
			if !results[i].ended() || results[i].State == "" {
				var err error
				if results[i], err = w.status(w.Turn); err != nil {
					return nil, err
				}
			}
			if results[i].ended() {
				ended++
			}
		}
		if ended == len(all) || anyWillDo && ended > 0 {
			return results, nil
		}
		pause := pollEvery
		if limit >= 0 {
			if pause = min(pause, time.Until(deadline)); pause <= 0 {
				return results, nil
			}
		}
		time.Sleep(pause)
	}
}
