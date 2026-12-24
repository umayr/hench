package transcript

import (
	"os"
	"strings"
	"testing"

	"github.com/umayr/hench/internal/rig"
)

func TestTailReadsLinesAsTheyGrow(t *testing.T) {
	path := t.TempDir() + "/log"
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	log := Tail{Path: path}
	var got []string
	long := strings.Repeat("x", 100<<10)
	for _, part := range []string{"on", "e\ntwo\nth", "ree\n" + long, "\n"} {
		_, _ = file.WriteString(part)
		log.Each(func(line []byte) { got = append(got, string(line)) })
	}
	rig.Same(t, got, "one", "two", "three", long)
}
