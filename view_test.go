package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

var testLooks = looksOf(config.Default().View)

// turnOf is a transcript of Claude's events.
func turnOf(events ...any) *transcript.Transcript {
	t := &transcript.Transcript{}
	claudeEvents(t, events...)
	return t
}

func claudeEvents(t *transcript.Transcript, events ...any) {
	reader := &claudeReader{emit: func(u acp.Update) { t.Add(acp.Raw(u)) }}
	for _, event := range events {
		reader.read(acp.Raw(event))
	}
}

func said(parts ...object) object {
	return object{"type": "assistant", "message": object{"content": parts}}
}
func text(text string) object { return said(object{"type": "text", "text": text}) }
func use(id, name string, input object) object {
	return said(object{"type": "tool_use", "id": id, "name": name, "input": input})
}
func bash(id, command string) object { return use(id, "Bash", object{"command": command}) }
func answered(id, content string) object {
	return object{"type": "user", "message": object{"content": []object{{"type": "tool_result", "tool_use_id": id, "content": content}}}}
}
func refused(id, content string) object {
	return object{"type": "user", "message": object{"content": []object{{"type": "tool_result", "tool_use_id": id, "is_error": true, "content": content}}}}
}

func rowsOf(t *transcript.Transcript, columns int, cwd string) []row {
	return layout(t.Items, painter{looks: testLooks, cwd: cwd, width: columns}.rows)
}

// shown is the text of the rows, without the padding around steps.
func shown(t *transcript.Transcript, columns int) []string {
	var lines []string
	for _, r := range rowsOf(t, columns, "/w/app") {
		if r.text != "" || r.state == transcript.Plain {
			lines = append(lines, ansi.Strip(r.text))
		}
	}
	return lines
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMessageAndItsCallsAreOneStep(t *testing.T) {
	turn := &transcript.Transcript{}
	claudeEvents(turn, text("Read the **code**.\n- `a/**/b*`"), bash("1", "cd /w/app && python3 - <<E\nprint(1)\nE"),
		use("2", "Read", object{"file_path": "/w/app/x.go"}))
	// While it runs, the call it's on shows too.
	same(t, shown(turn, 80), "  ● ▶ Bash + Read: Read the code. …", "    ● Read x.go")
	claudeEvents(turn, answered("1", "fine"), refused("2", "Exit code 1"))
	matches(t, shown(turn, 80)[0], "^  ● ▶ Bash")
	claudeEvents(turn, text("Done"))
	same(t, shown(turn, 80), "  ! ▶ Bash + Read: Read the code. …", "", "  Done")
	turn.Items[0].Open = true
	same(t, shown(turn, 80)[:4],
		"  ! ▼ Bash + Read: Read the code.",
		"                   • a/**/b*",
		"    ✓ Bash $ python3 - <<E ↵ print(1) ↵ E",
		"    ✗ Read failed · exit 1 · x.go")
}

func TestStepWithOneCallOpensIntoItsOutput(t *testing.T) {
	turn := turnOf(text("Listing."), bash("1", "ls"), answered("1", "a"))
	turn.End()
	same(t, shown(turn, 80), "  ✓ Bash: Listing.")
	turn.Items[0].Open = true
	same(t, shown(turn, 80), "  ✓ Bash: Listing.", "    │ ls", "    ├─", "    │ a")
	turn.Items[0].Open = false
	claudeEvents(turn, refused("1", "Exit code 2\nno"))
	same(t, shown(turn, 80), "  ✗ Bash: Listing.", "    failed · exit 2 · no")

	turn = turnOf(text("Fix"), use("1", "Edit", object{"file_path": "/w/app/a.go", "old_string": "x", "new_string": "y"}))
	turn.Items[0].Open = true
	same(t, shown(turn, 80)[1:4], "    a.go", "    │ x", "    │ y")
}

func TestClosedStepIsOneLineAndCountsItsTools(t *testing.T) {
	step := func(n int) []string {
		events := []any{text(strings.Repeat("word ", 90))}
		for i, name := range []string{"Bash", "Read", "Bash", "Edit", "Write"}[:n] {
			events = append(events, use(strconv.Itoa(i), name, object{}), answered(strconv.Itoa(i), ""))
		}
		turn := turnOf(events...)
		turn.End()
		return shown(turn, 80)
	}
	for n, start := range map[int]string{1: "✓ Bash: word", 3: "✓ ▶ Bash ×2 + Read: word", 4: "✓ ▶ Bash ×2 + Read + Edit: word", 5: "✓ ▶ Bash ×2 + Read + 2 more: word"} {
		rows := step(n)
		equal(t, len(rows), 1)
		equal(t, strings.HasPrefix(rows[0], "  "+start) && strings.HasSuffix(rows[0], " …"), true)
		equal(t, ansi.StringWidth(rows[0]) <= 78, true)
	}
}

func TestStepsArePaddedInTheirOwnBackground(t *testing.T) {
	turn := turnOf(bash("1", "x"), answered("1", ""), bash("2", "y"), refused("2", "Exit code 1"),
		text("Look"), bash("3", "z"), text("Done"))
	var shape []string
	for _, r := range rowsOf(turn, 80, "/w") {
		shape = append(shape, fmt.Sprint(r.text != "", r.state))
	}
	same(t, shape, fmt.Sprint(false, transcript.Succeeded), fmt.Sprint(true, transcript.Succeeded), fmt.Sprint(true, transcript.Failed), fmt.Sprint(false, transcript.Failed),
		fmt.Sprint(false, transcript.Plain), fmt.Sprint(false, transcript.Running), fmt.Sprint(true, transcript.Running), fmt.Sprint(false, transcript.Running),
		fmt.Sprint(false, transcript.Plain), fmt.Sprint(true, transcript.Plain))
}

func TestRowKeepsItsBackgroundToTheEdge(t *testing.T) {
	r := rowsOf(turnOf(bash("1", "x"), answered("1", "")), 80, "/w")[1]
	for width, ending := range map[int]string{0: "\x1b[K\x1b[0m", 80: "  \x1b[0m"} {
		out := testLooks.paint(r, width)
		matches(t, out, `^\x1b\[0;38;2;248;248;242;48;2;\d+;\d+;\d+m`)
		equal(t, strings.HasSuffix(out, ending), true)
		// Nothing inside resets the background or drops to the theme's own text colour.
		equal(t, regexp.MustCompile(`\x1b\[(0|39)m`).MatchString(strings.TrimSuffix(out, ending)), false)
	}
	equal(t, ansi.StringWidth(testLooks.paint(r, 80)), 80)
	equal(t, testLooks.paint(row{text: "plain"}, 80), "plain")
}

func TestColoursAreTheUsers(t *testing.T) {
	v := config.Default().View
	equal(t, looksOf(v)[transcript.Running], look{mark: "●", fore: "38;2;189;147;249", back: "48;2;51;45;70", text: "38;2;248;248;242"})
	equal(t, looksOf(v)[transcript.Stopped].back, "48;2;33;34;44")
	v.Background, v.Text = "#ffffff", "#000000"
	light := looksOf(v)
	// The default colours' own backgrounds are for the dark one.
	equal(t, light[transcript.Running], look{mark: "●", fore: "38;2;189;147;249", back: "48;2;248;243;255", text: "38;2;0;0;0"})
	equal(t, light.paint(row{text: "a" + red("b"), state: transcript.Stopped}, 3),
		"\x1b[0;38;2;0;0;0;48;2;255;255;255ma\x1b[31mb\x1b[38;2;0;0;0m \x1b[0m")
}

func TestOpenCallShowsItsWholeCommandAndOutput(t *testing.T) {
	turn := turnOf(bash("1", "one\ntwo"), answered("1", strings.Repeat("x", 90)+"\nend\n"))
	turn.Items[0].Open = true
	same(t, shown(turn, 68), "  ✓ Bash $ one ↵ two", "    │ one", "    │ two", "    ├─",
		"    │ "+strings.Repeat("x", 60), "    │ "+strings.Repeat("x", 30), "    │ end")
	turn = turnOf(use("1", "Edit", object{"file_path": "/w/app/a", "old_string": "old", "new_string": "new"}))
	turn.Items[0].Open = true
	same(t, shown(turn, 68)[1:], "    │ old", "    │ new", "    ├─", "    │ (still running)")
	turn = turnOf(use("1", "Grep", object{"pattern": "x"}), answered("1", ""))
	turn.Items[0].Open = true
	same(t, shown(turn, 68)[1:], "    │ {", `    │   "pattern": "x"`, "    │ }", "    ├─", "    │ (no output)")
}

func TestFailedCallShowsItsError(t *testing.T) {
	same(t, shown(turnOf(bash("1", "x"), refused("1", "Exit code 1\nTraceback\nKeyError: a")), 80),
		"  ✗ Bash failed · exit 1 · KeyError: a · $ x")
	same(t, shown(turnOf(use("1", "Edit", object{"file_path": "/w/app/a"}), refused("1", "<tool_use_error>Not read\nyet</tool_use_error>")), 80),
		"  ✗ Edit failed · Not read · a")
	equal(t, len(turnOf("not an event", nil, object{"type": "system"}).Items), 0)
}

func TestNoControlSequenceReachesTheTerminal(t *testing.T) {
	turn := turnOf(text("a\x1b[2Jb\rc\x07"), bash("1", "x\x1b[2J"), answered("1", "\x1b]0;title\x07out\x1b[?1049l\u009b2J"))
	turn.Items[0].Open = true
	var all string
	for _, r := range rowsOf(turn, 80, "/w") {
		all += r.text
	}
	matches(t, all, "abc")
	// Only colours and weights, which the view adds itself.
	left := regexp.MustCompile(`\x1b\[[\d;]+m`).ReplaceAllString(all, "")
	equal(t, regexp.MustCompile("[\x00-\x1f\u0080-\u009f]").MatchString(left), false)
}

func TestTextWrapsAtWordsByWhatIsVisible(t *testing.T) {
	same(t, wrap("one two three", 7), "one two", "three")
	same(t, wrap("\x1b[1mone\x1b[22m two", 7), "\x1b[1mone\x1b[22m two")
	same(t, wrap("a abcdefghij b", 4), "a", "abcd", "efgh", "ij b")
	same(t, chop("日本語", 4), "日本", "語")
	same(t, shown(turnOf(text("- alpha beta gamma delta epsilon zeta")), 30), "  • alpha beta gamma delta", "    epsilon zeta")
	rows := rowsOf(turnOf(text("**alpha beta gamma delta epsilon** zeta")), 30, "/w")
	equal(t, rows[0].text, "  \x1b[1malpha beta gamma delta\x1b[0m")
	equal(t, rows[1].text, "  \x1b[1mepsilon\x1b[22m zeta")
}

func TestCallsFillAWidePaneAndMessagesDoNot(t *testing.T) {
	rows := shown(turnOf(bash("1", strings.Repeat("x", 300)), text(strings.Repeat("word ", 80))), 200)
	equal(t, ansi.StringWidth(rows[0]), 198)
	for _, line := range rows[1:] {
		equal(t, ansi.StringWidth(line) <= 112, true)
	}
}

type testScreen struct{ *screen }

func screenOf(turn *transcript.Transcript, rows int) testScreen {
	s := newScreen(turn, testLooks, "/w/app", "title")
	s.columns, s.rows = 80, rows
	return testScreen{screen: s}
}

func (s testScreen) lines() []string { return s.at(0) }
func (s testScreen) at(frame int) []string {
	var lines []string
	for _, line := range s.draw(frame) {
		lines = append(lines, strings.TrimRight(ansi.Strip(line), " "))
	}
	return lines
}
func (s testScreen) click(y int) { s.press(y); s.release(y) }

func many(n int) *transcript.Transcript {
	turn := &transcript.Transcript{}
	for i := range n {
		claudeEvents(turn, bash(strconv.Itoa(i), fmt.Sprintf("c%d", i)))
	}
	return turn
}

func TestClickingOpensACallInPlaceAndClosesIt(t *testing.T) {
	turn := turnOf(bash("1", "ls"), answered("1", "a\nb"), bash("2", "pwd"), answered("2", "/w"))
	s := screenOf(turn, 8)
	same(t, s.lines()[2:5], "  ✓ Bash $ ls", "  ✓ Bash $ pwd", "")
	s.click(2)
	same(t, s.lines()[2:7], "› ✓ Bash $ ls", "    │ ls", "    ├─", "    │ a", "    │ b")
	matches(t, s.lines()[7], "↓ 2 more")
	s.click(4)
	equal(t, turn.Items[0].Open, false)
	// A drag, the title and the footer open nothing.
	s.press(2)
	s.release(3)
	s.click(0)
	s.click(7)
	equal(t, turn.Items[0].Open || turn.Items[1].Open, false)
}

func TestViewFollowsUntilScrolledUp(t *testing.T) {
	turn := many(9)
	s := screenOf(turn, 7)
	matches(t, s.lines()[4], "c8")
	s.scrollBy(-wheelRows)
	claudeEvents(turn, bash("9", "c9"))
	matches(t, s.lines()[4], "c5")
	s.key("G")
	claudeEvents(turn, bash("10", "c10"))
	matches(t, s.lines()[4], "c10")
}

func TestKeyboardSelectsAndOpensCalls(t *testing.T) {
	turn := many(9)
	s := screenOf(turn, 7)
	s.lines()
	for range 9 {
		s.key("k")
	}
	matches(t, s.lines()[2], `^› ⠋ Bash \$ c0`)
	for range 8 {
		s.key("j")
		equal(t, slices.ContainsFunc(s.lines(), func(l string) bool { return strings.HasPrefix(l, "›") }), true)
	}
	for range 8 {
		s.key("k")
	}
	s.key("enter")
	equal(t, turn.Items[0].Open, true)
}

func TestClickingOpensAStepThenACallInIt(t *testing.T) {
	turn := turnOf(text("Look"), bash("1", "ls"), answered("1", "a"), bash("2", "pwd"), answered("2", "/w"), text("Done"))
	s := screenOf(turn, 12)
	s.lines()
	s.click(2)
	s.click(3)
	same(t, s.lines()[2:8], "  ✓ ▼ Bash ×2: Look", "›   ✓ Bash $ ls", "      │ ls", "      ├─", "      │ a", "    ✓ Bash $ pwd")
	s.click(10)
	equal(t, turn.Items[1].Open, false)
	// The padding belongs to the step too.
	s.click(1)
	same(t, s.lines()[1:6], "", "› ✓ ▶ Bash ×2: Look", "", "", "  Done")
}

func TestOnlyRunningMarksTurn(t *testing.T) {
	turn := turnOf(text("● is a mark"), bash("1", "echo ●"), bash("2", "x"), answered("2", ""))
	turn.Items[0].Open = true
	s := screenOf(turn, 9)
	same(t, s.at(0)[2:5], "  ⠋ ▼ Bash ×2: ● is a mark", "    ⠋ Bash $ echo ●", "    ✓ Bash $ x")
	matches(t, s.at(1)[2], "^  ⠙ ▼ Bash")
	matches(t, s.at(1)[8], "^  ⠙ running")
}

func TestHelpOpensBelowTheFooter(t *testing.T) {
	turn := many(30)
	s := screenOf(turn, 30)
	before := s.lines()
	s.key("?")
	open := s.lines()
	equal(t, len(open), 30)
	foot := slices.IndexFunc(open, func(l string) bool { return strings.HasSuffix(l, "? close help") })
	equal(t, slices.IndexFunc(open, func(l string) bool { return strings.Contains(l, "stop the worker") }) > foot, true)
	matches(t, s.at(1)[foot], "⠙ running")
	s.key("esc")
	same(t, s.lines(), before...)
	// A short pane keeps the output on screen.
	s.rows = 9
	s.key("?")
	equal(t, len(s.lines()), 9)
	matches(t, strings.Join(s.lines(), "\n"), "c29")
}

func TestFooterHasTheBackgroundOfItsState(t *testing.T) {
	s := screenOf(many(30), 20)
	back := func(of transcript.State) string { return testLooks[of].back + "m" }
	foot := s.draw(0)[17:]
	equal(t, foot[0], "")
	equal(t, strings.Contains(foot[1], back(transcript.Running)) && strings.Contains(foot[2], back(transcript.Running)), true)
	matches(t, ansi.Strip(foot[2]), `^  ⠋ running {61}\? help  $`)
	s.status, s.state = "✓ finished", transcript.Succeeded
	equal(t, strings.Contains(s.draw(0)[19], back(transcript.Succeeded)), true)
	s.key("?")
	at := slices.IndexFunc(s.lines(), func(l string) bool { return strings.Contains(l, "finished") })
	equal(t, strings.Contains(s.draw(0)[at+1], back(transcript.Succeeded)), true)
	for _, rows := range []int{20, 10, 3, 1} {
		s.rows = rows
		equal(t, len(s.draw(0)) <= max(rows, 3), true)
	}
}

func TestFooterSaysHowTheTurnEnded(t *testing.T) {
	for want, r := range map[string]worker.Result{
		"✓ finished in 1m 30s · 1 denied": {OK: true, Reason: "finished", DurationMS: 90_400, Denied: []string{"Bash"}},
		"✗ failed: no result, exit 1":     {State: "failed", Reason: "no result, exit 1"},
		"? needs an answer":               {State: "asking", Reason: "needs an answer", DurationMS: 5000},
		"■ stopped in 5s":                 {State: "stopped", DurationMS: 5000},
	} {
		equal(t, ansi.Strip(footer(r)), want)
	}
}

func TestCallsAreMarkedByHowTheyWent(t *testing.T) {
	turn := turnOf(bash("1", "x"), bash("2", "x"), bash("3", "x"), answered("1", "fine"), refused("2", "Exit code 1"))
	marks := func() string {
		var all string
		for _, line := range shown(turn, 80) {
			all += string([]rune(strings.TrimSpace(line))[0])
		}
		return all
	}
	equal(t, marks(), "✓✗●")
	turn.End()
	equal(t, marks(), "✓✗■")
}

func TestBackgroundCommandRunsUntilItsOwnEnd(t *testing.T) {
	for summary, mark := range map[string]string{
		"completed (exit code 0)": "✓", "failed with exit code 3": "✗", "stopped": "■",
	} {
		turn := &transcript.Transcript{}
		var states []string
		reader := &claudeReader{emit: func(u acp.Update) {
			turn.Add(acp.Raw(u))
			if u.State != "" {
				states = append(states, fmt.Sprint(u.State, len(*u.Background)))
			}
		}}
		started := answered("1", "Command running in background with ID: b1.")
		started["tool_use_result"] = object{"backgroundTaskId": "b1"}
		reader.read(acp.Raw(bash("1", "x")))
		reader.read(acp.Raw(started))
		reader.read(acp.Raw(object{"type": "result", "subtype": "success"}))
		matches(t, shown(turn, 80)[0], "●")
		status, _, _ := strings.Cut(summary, " ")
		reader.read(acp.Raw(object{"type": "system", "subtype": "task_notification", "task_id": "b1", "tool_use_id": "1", "status": status, "summary": summary}))
		matches(t, shown(turn, 80)[0], mark)
		reader.read(acp.Raw(object{"type": "system", "subtype": "init"}))
		same(t, states, "running1", "idle1", "idle0", "running0")
	}
}

func TestWokenTurnReportsItsLastMessageAndEveryDenial(t *testing.T) {
	reader := &claudeReader{emit: func(acp.Update) {}}
	reader.read(acp.Raw(object{"type": "result", "subtype": "success", "result": "waiting", "permission_denials": []object{{"tool_name": "Bash"}}}))
	reader.read(acp.Raw(object{"type": "result", "subtype": "success", "result": "done"}))
	r := reader.outcome("", false)
	equal(t, fmt.Sprintf("%v %s %v", r.OK, r.Report, r.Denied), "true done [Bash]")
	equal(t, reader.outcome("exit 1", false).OK, false)
	equal(t, (&claudeReader{}).outcome("exit 1", false).Reason, "no result, exit 1")
}

func TestPiEventsReadAsTheStepsTheViewShows(t *testing.T) {
	turn := &transcript.Transcript{}
	reader := &piReader{emit: func(u acp.Update) { turn.Add(acp.Raw(u)) }}
	for _, event := range []any{
		object{"type": "message_end", "message": object{"role": "assistant", "content": []object{
			{"type": "text", "text": "Checking."},
			{"type": "toolCall", "id": "1", "name": "bash", "arguments": object{"command": "ls /no"}},
			{"type": "toolCall", "id": "2", "name": "edit", "arguments": object{"path": "/w/app/a.go", "edits": []object{{"oldText": "x", "newText": "y"}}}},
		}}},
		object{"type": "tool_execution_end", "toolCallId": "1", "isError": true, "result": object{
			"content": []object{{"type": "text", "text": "ls: no such file\n\nCommand exited with code 1"}}, "structuredContent": object{"exit_code": 1},
		}},
		// Only some tools' structured content is an object: a read's is the file's text.
		object{"type": "tool_execution_end", "toolCallId": "2", "result": object{"content": []object{}, "structuredContent": "text"}},
		"not an event",
	} {
		reader.read(acp.Raw(event))
	}
	turn.Items[0].Open = true
	same(t, shown(turn, 80), "  ● ▼ Bash + Edit: Checking.", "    ✗ Bash failed · exit 1 · ls: no such file · $ ls /no", "    ✓ Edit a.go")
}

func TestOtherAgentsCallsShowWhatTheySay(t *testing.T) {
	turn := &transcript.Transcript{}
	for _, u := range []string{
		`{"sessionUpdate":"agent_message_chunk","messageId":"a","content":{"type":"text","text":"Hel"}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"a","content":{"type":"text","text":"lo"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","title":"Run the tests","kind":"execute","status":"in_progress","content":[{"type":"terminal","terminalId":"t"}]}`,
		`{"sessionUpdate":"terminal_update","terminalId":"t","command":"go test","output":{"data":"b2s="}}`,
		`{"sessionUpdate":"terminal_output_chunk","terminalId":"t","data":"IQ=="}`,
		`{"sessionUpdate":"terminal_update","terminalId":"t","exitStatus":{"exitCode":2}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"failed"}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"a","content":{"type":"text","text":"Then this"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"2","title":"Edit a","kind":"edit","status":"completed","content":[{"type":"diff","path":"/w/app/a","oldText":"x","newText":"y"}]}`,
		`{"sessionUpdate":"something_new"}`,
	} {
		turn.Add([]byte(u))
	}
	turn.End()
	same(t, shown(turn, 80), "  ✗ Run: Hello", "    failed · exit 2 · ok!", "", "  ✓ Edit: Then this")
	turn.Items[0].Open, turn.Items[1].Open = true, true
	same(t, shown(turn, 80), "  ✗ Run: Hello", "    │ go test", "    ├─", "    │ ok!", "",
		"  ✓ Edit: Then this", "    │ x", "    │ y", "    ├─", "    │ (no output)")
	equal(t, turn.LastMessage(), "Then this")
}

func TestLinesAreReadWholeHoweverTheyArrive(t *testing.T) {
	var got []string
	w := &lineWriter{line: func(line []byte) { got = append(got, string(line)) }}
	for _, part := range []string{"on", "e\ntwo\nth", "", "ree"} {
		_, _ = w.Write([]byte(part))
	}
	w.flush()
	same(t, got, "one", "two", "three")
}

func TestTailReadsLinesAsTheyGrow(t *testing.T) {
	path := t.TempDir() + "/log"
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	log := transcript.Tail{Path: path}
	var got []string
	long := strings.Repeat("x", 100<<10)
	for _, part := range []string{"on", "e\ntwo\nth", "ree\n" + long, "\n"} {
		_, _ = file.WriteString(part)
		log.Each(func(line []byte) { got = append(got, string(line)) })
	}
	same(t, got, "one", "two", "three", long)
}

// A pane that nothing happens in must cost nothing but looking at the files.
func TestViewDrawsOnlyWhenSomethingChanged(t *testing.T) {
	w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
	if err := proc.Record(w.Files(1).Run, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title"), spin: time.Hour, frame: 1}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	m.View()
	drawn := m.drawn
	m.Update(pollMsg{})
	m.View()
	equal(t, m.drawn == drawn, true)
	line := string(acp.Raw(acp.Notification{JSONRPC: "2.0", Method: "session/update", Params: acp.UpdateParams{Update: acp.Raw(acp.MessageChunk("a", "hi"))}})) + "\n"
	if err := os.WriteFile(w.Files(1).Log, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Update(pollMsg{})
	equal(t, m.drawn == nil, true)
	matches(t, m.View().Content, "hi")
}

func TestLoadersTurnInPlace(t *testing.T) {
	s := screenOf(turnOf(bash("1", "ls"), answered("1", "a"), bash("2", "sleep")), 20)
	at := s.at(0)
	// Each loader is redrawn where the drawing has it, in the same style.
	equal(t, len(s.loaders), 2)
	raw := s.draw(0)
	for i, l := range s.loaders {
		equal(t, string([]rune(at[l.y])[l.x]), spinner[0])
		one := strings.Split(s.turn(0), ansi.RestoreCursor)[i]
		_, painted, _ := strings.Cut(one, "H")
		glyph := strings.TrimSuffix(painted, "\x1b[0m")
		glyph = glyph[strings.Index(glyph, "m")+1:]
		equal(t, strings.Contains(raw[l.y], strings.SplitAfter(glyph, spinner[0])[0]), true)
	}
	matches(t, s.turn(1), "⠙.*⠙")
}

func TestReportMayHoldBackticks(t *testing.T) {
	schema := []byte(`{"type":"object","required":["s"]}`)
	object := "{\"s\":\"use ```go\\nx``` here\"}"
	for _, report := range []string{object, "```json\n" + object + "\n```", "Here:\n```\n" + object + "\n```\nDone."} {
		r := worker.Result{OK: true, Report: report}
		matchSchema(&r, schema)
		equal(t, string(r.Data), object)
	}
}

func TestViewStaysOnceItsWorkerIsDeleted(t *testing.T) {
	for state, shown := range map[string]tea.ProgramState{"finished": tea.ProgramStateDone, "asking": tea.ProgramStateIdle} {
		w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
		_ = os.WriteFile(w.Files(1).Log, nil, 0o600)
		_ = disk.WriteJSON(w.Files(1).Result, worker.Result{OK: state == "finished", State: worker.State(state), Reason: state, Question: "Which?"})
		f := transcript.NewFollower(w, 1, 1)
		claudeEvents(&f.Transcript, text("All done."))
		m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title"), program: "hench"}
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
		m.poll()
		_ = os.RemoveAll(w.Dir)
		_, next := m.Update(goneMsg{})
		equal(t, next == nil, true) // It neither quits nor looks again.
		v := m.View()
		equal(t, v.AltScreen, true)
		equal(t, v.ProgramResume == nil, true)
		equal(t, v.ProgramStatus.State, shown)
		matches(t, strings.Join(m.screen.draw(0), "\n"), `(?s)All done\..*`+state+`.* · deleted`)
	}
}

func TestViewClosesOnceItsTurnIsLongOver(t *testing.T) {
	for _, each := range []struct {
		state                     string
		ok, resumed, deleted, end bool
	}{
		{state: "finished", ok: true, end: true},
		{state: "finished", ok: true, deleted: true, end: true},
		{state: "failed"},
		{state: "failed", resumed: true, end: true},
		{state: "failed", deleted: true, end: true},
		{state: "stopped"},
		{state: "asking", ok: true},
		{state: "asking", ok: true, resumed: true, end: true},
	} {
		w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
		_ = os.WriteFile(w.Files(1).Log, nil, 0o600)
		_ = disk.WriteJSON(w.Files(1).Result, worker.Result{OK: each.ok, State: worker.State(each.state)})
		if each.resumed {
			_ = os.WriteFile(w.Files(2).Brief, nil, 0o600)
		}
		f := transcript.NewFollower(w, 1, 1)
		m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title"), closeAfter: time.Hour}
		quits := func(idle time.Duration) bool {
			m.touched, m.closing = now().Add(-idle), false
			_, _ = m.Update(goneMsg{})
			return m.closing && !m.gone || m.gone && m.expired()
		}
		m.poll()
		equal(t, now().Sub(m.touched) < time.Minute, true) // Its end counts as use.
		if each.deleted {
			_ = os.RemoveAll(w.Dir)
		}
		equal(t, quits(59*time.Minute), false)
		equal(t, quits(61*time.Minute), each.end)
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		equal(t, m.expired(), false)
		m.closeAfter = 0
		equal(t, quits(61*time.Minute), false)
	}
}

func TestTitleAndMessageSayWhatTheWorkerDoes(t *testing.T) {
	w := &worker.Worker{Name: "x", Model: "claude-bridge/small", Turn: 1, Dir: t.TempDir()}
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/w/app", "title")}
	shows := func(state tea.ProgramState, message string) {
		t.Helper()
		m.drawn = nil
		v := m.View()
		equal(t, v.WindowTitle, "x · small")
		equal(t, v.ProgramStatus.State, state)
		equal(t, v.ProgramStatus.Message, message)
	}
	shows(tea.ProgramStateWorking, "Thinking")
	claudeEvents(&f.Transcript, text("Looking."), bash("1", "go test\n./..."))
	shows(tea.ProgramStateWorking, "Bash: $ go test ↵ ./...")
	claudeEvents(&f.Transcript, answered("1", "ok"), text("\n## The **parser** is `fixed`.\n\nMore."))
	shows(tea.ProgramStateWorking, "The parser is fixed.")
	f.Ended = true
	for _, each := range []struct {
		result  worker.Result
		state   transcript.State
		shown   tea.ProgramState
		message string
	}{
		{worker.Result{OK: true, State: "finished"}, transcript.Succeeded, tea.ProgramStateDone, "The parser is fixed."},
		{worker.Result{State: "failed", Reason: "no\x1b[31m model"}, transcript.Failed, tea.ProgramStateError, "no model"},
		{worker.Result{State: "stopped"}, transcript.Stopped, tea.ProgramStateIdle, "stopped"},
	} {
		f.Result, m.screen.state = each.result, each.state
		shows(each.shown, each.message)
	}
}

func TestViewIsBlockedUntilItsQuestionIsAnswered(t *testing.T) {
	w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
	for _, file := range []string{w.Files(1).Log, w.Files(1).Brief} {
		_ = os.WriteFile(file, nil, 0o600)
	}
	_ = disk.WriteJSON(w.Files(1).Result, worker.Result{State: "asking", Reason: "needs an answer", Question: "**Which** port?"})
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title")}
	m.poll()
	m.Update(goneMsg{})
	shown := m.View().ProgramStatus
	equal(t, shown.State, tea.ProgramStateBlocked)
	equal(t, shown.Kind, tea.ProgramStatusKindQuestion)
	equal(t, shown.Message, "Which port?")
	_ = os.WriteFile(w.Files(2).Brief, nil, 0o600)
	m.Update(goneMsg{})
	equal(t, m.View().ProgramStatus.State, tea.ProgramStateDone)
	equal(t, m.View().ProgramStatus.Message, "Answered")
	matches(t, strings.Join(m.screen.draw(0), "\n"), "answered")
}

func TestViewComesBackUnlessItWasClosed(t *testing.T) {
	w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title")}
	m.program = "hench"
	same(t, m.View().ProgramResume.Args, "hench", "attach", "x")
	_, quit := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	equal(t, quit != nil, true)
	equal(t, m.View().ProgramResume == nil, true)
}

func TestOwnNameIsThePathUnlessTheNameFindsIt(t *testing.T) {
	self, _ := os.Executable()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	equal(t, ownName(), self)
	if err := os.Symlink(self, dir+"/hench"); err != nil {
		t.Fatal(err)
	}
	equal(t, ownName(), "hench")
}

func TestAppIsTheAgentUnlessSet(t *testing.T) {
	c := &config.Config{Agents: map[string]config.Agent{"claude-acp": {ACP: "x", App: "claude-code"}, "codex": {ACP: "x"}}}
	for agent, app := range map[string]string{"claude": "claude-code", "pi": "pi", "codex": "codex", "claude-acp": "claude-code"} {
		equal(t, c.App(agent), app)
	}
	c = config.Default()
	c.Agents = map[string]config.Agent{"pi": {App: "not a name"}}
	equal(t, c.Check() != nil, true)
}
