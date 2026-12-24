package transcript

import (
	"bytes"
	"os"
)

// Tail reads the whole lines added to a file since the last call.
type Tail struct {
	Path string
	file *os.File
	rest []byte
}

// Each calls line for every whole line added since the last time, and says whether
// there was one. The line is only good until it returns.
func (t *Tail) Each(line func([]byte)) bool {
	if t.file == nil {
		file, err := os.Open(t.Path)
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

// Close frees the file. It's fine to do when there never was one.
func (t *Tail) Close() {
	if t.file != nil {
		_ = t.file.Close()
	}
}
