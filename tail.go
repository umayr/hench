package main

import (
	"bytes"
	"os"
)

// tail reads the whole lines added to a file since the last call.
type tail struct {
	path string
	file *os.File
	rest []byte
}

// each calls line for every whole line added since the last time, and says whether
// there was one. The line is only good until it returns.
func (t *tail) each(line func([]byte)) bool {
	if t.file == nil {
		file, err := os.Open(t.path)
		if err != nil {
			return false
		}
		t.file = file
	}
	found := false
	buffer := make([]byte, 32<<10)
	for {
		n, _ := t.file.Read(buffer)
		if n == 0 {
			return found
		}
		data := buffer[:n]
		for {
			first, more, ended := bytes.Cut(data, []byte("\n"))
			if !ended {
				t.rest = append(t.rest, data...)
				break
			}
			if len(t.rest) > 0 {
				first = append(t.rest, first...)
				t.rest = nil
			}
			line(first)
			found, data = true, more
		}
	}
}
