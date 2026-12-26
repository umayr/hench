package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/worker"
)

func TestQuestionIsTheEndOfAReport(t *testing.T) {
	for report, want := range map[string]string{
		"Done.": "", "The QUESTION: line is parsed.": "", "QUESTION:": "",
		"QUESTION: a?\nThen.\nQUESTION: b?\n":   "b?",
		"Half done.\n\n## QUESTION: Which one?": "Which one?",
	} {
		rig.Equal(t, questionIn(report), want)
	}
}

func TestWokenTurnReportsWhatItSaidWithNothingRunningAndEveryDenial(t *testing.T) {
	reader := &ClaudeReader{Emit: func(acp.Update) {}}
	say := func(event rig.Object) { reader.Read(acp.Raw(event)) }
	result := func(text string) { say(rig.Object{"type": "result", "subtype": "success", "result": text}) }
	run := func(id string) {
		event := rig.Answered("1", "started")
		event["tool_use_result"] = rig.Object{"backgroundTaskId": id}
		say(event)
	}
	end := func(id string) {
		say(rig.Object{"type": "system", "subtype": "task_notification", "task_id": id, "status": "completed"})
	}
	run("a")
	say(rig.Object{"type": "result", "subtype": "success", "result": "waiting", "permission_denials": []rig.Object{{"tool_name": "Bash"}}})
	end("a")
	result("the report")
	result("")
	result("noted")
	result("the report")
	r := reader.outcome("", false)
	rig.Equal(t, fmt.Sprintf("%v %q %v", r.OK, r.Report, r.Denied), `true "the report\n\nnoted" [Bash]`)
	rig.Equal(t, r.Last, "the report")
	rig.Equal(t, reader.outcome("exit 1", false).OK, false)
	rig.Equal(t, (&ClaudeReader{}).outcome("exit 1", false).Reason, "no result, exit 1")
	// JSON is one result's, and so is an error.
	rig.Equal(t, reader.outcome("", true).Report, "the report")
	say(rig.Object{"type": "result", "subtype": "success", "is_error": true, "result": "Usage limit reached"})
	r = reader.outcome("", false)
	rig.Equal(t, r.Report+", "+r.Reason, "Usage limit reached, Usage limit reached")
	// With nothing said at a quiet time, it's the last result.
	reader = &ClaudeReader{Emit: func(acp.Update) {}}
	run("b")
	result("first")
	result("second")
	rig.Equal(t, reader.outcome("", false).Report, "second")
}

func TestOnlyTheLastPartOfAReportAsks(t *testing.T) {
	for _, each := range []struct {
		results []string
		want    string
	}{
		{[]string{"QUESTION: old?", "Done."}, ""},
		{[]string{"Half done.", "QUESTION: which?"}, "which?"},
		{[]string{"QUESTION: which?", ""}, "which?"},
		{[]string{"QUESTION: which?", "Done.", "QUESTION: which?"}, "which?"},
	} {
		reader := &ClaudeReader{Emit: func(acp.Update) {}}
		for _, text := range each.results {
			reader.Read(acp.Raw(rig.Object{"type": "result", "subtype": "success", "result": text}))
		}
		r := reader.outcome("", false)
		(&turn{Worker: &worker.Worker{}}).judge(&r)
		rig.Equal(t, r.Question, each.want)
	}
}

func TestReportMayHoldBackticks(t *testing.T) {
	schema := []byte(`{"type":"object","required":["s"]}`)
	object := "{\"s\":\"use ```go\\nx``` here\"}"
	for _, report := range []string{object, "```json\n" + object + "\n```", "Here:\n```\n" + object + "\n```\nDone."} {
		r := worker.Result{OK: true, Report: report}
		matchSchema(&r, schema)
		rig.Equal(t, string(r.Data), object)
	}
}

func TestLinesAreReadWholeHoweverTheyArrive(t *testing.T) {
	var got []string
	w := &lineWriter{line: func(line []byte) { got = append(got, string(line)) }}
	for _, part := range []string{"on", "e\ntwo\nth", "", "ree"} {
		_, _ = w.Write([]byte(part))
	}
	w.flush()
	rig.Same(t, got, "one", "two", "three")
}

func TestInstructionsOfParentFoldersAreFound(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	top := filepath.Join(root, "repo")
	deep := filepath.Join(top, "a/b")
	for _, name := range []string{"AGENTS.md", "repo/AGENTS.md", "repo/.git/HEAD", "repo/a/AGENTS.md", "repo/a/b/AGENTS.md"} {
		write(name, name)
	}
	rig.Equal(t, fmt.Sprint(agentsFiles(deep)), fmt.Sprintf("[%s/AGENTS.md %[1]s/a/AGENTS.md %[1]s/a/b/AGENTS.md]", top))
	// Claude reads these two itself.
	write("repo/a/CLAUDE.md", "See @AGENTS.md")
	if err := os.Symlink("AGENTS.md", filepath.Join(top, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	rig.Equal(t, fmt.Sprint(agentsFiles(deep)), fmt.Sprintf("[%s/AGENTS.md]", deep))
	write("other/x/file", "")
	rig.Equal(t, len(agentsFiles(filepath.Join(root, "other/x"))), 0)
}
