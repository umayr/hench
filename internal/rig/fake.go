package rig

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/umayr/hench/internal/acp"
)

func say(value any) { fmt.Println(string(acp.Raw(value))) }

// Object is any JSON object.
type Object = map[string]any

// ownPart is a brief without what hench adds.
func ownPart(brief string) string {
	own, _, _ := strings.Cut(brief, "\n\nNo one is at the keyboard.")
	own = regexp.MustCompile(`\n\nOthers share this machine\.[^\n]*`).ReplaceAllString(own, "")
	return own
}

func noteCall() string {
	input, _ := io.ReadAll(os.Stdin)
	input = []byte(ownPart(string(input)))
	cwd, _ := os.Getwd()
	file, _ := os.OpenFile(os.Getenv("HENCH_TEST_CALLS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(file, string(acp.Raw(Object{"args": os.Args[1:], "cwd": cwd, "env": os.Environ(), "brief": string(input)})))
	file.Close()
	return strings.TrimSpace(string(input))
}

// hold runs until the signal the real agent is stopped with.
func hold(stop os.Signal) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	for got := range signals {
		if got == stop {
			return
		}
	}
}

func fakeClaude() {
	brief := noteCall()
	end := func(bad bool, more Object) {
		event := Object{"type": "result", "subtype": "success", "is_error": bad, "result": "did " + brief, "usage": Object{
			"input_tokens": 100, "cache_read_input_tokens": 9000, "cache_creation_input_tokens": 900, "output_tokens": 500,
		}}
		if bad {
			event["subtype"] = "broke"
		}
		for key, value := range more {
			event[key] = value
		}
		say(event)
	}
	switch brief {
	case "hold":
		hold(syscall.SIGINT)
		end(true, nil)
	case "busy":
		say(Said(Object{"type": "text", "text": "Running the\ntests."}))
		say(Bash("1", "false"))
		say(Refused("1", "no"))
		say(Bash("2", "go test ./..."))
		hold(syscall.SIGINT)
		end(true, nil)
	case "crash":
		// Agents run each command in a process group of its own.
		child := exec.Command("sleep", "60")
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		_ = child.Start()
		_ = os.WriteFile("child", []byte(fmt.Sprint(child.Process.Pid)), 0o600)
		hold(syscall.SIGINT)
	case "leave a child":
		child := exec.Command("sleep", "60")
		child.Stdout = os.Stdout
		_ = child.Start()
		end(false, nil)
	case "overspend":
		say(Said(Object{"type": "text", "text": "Starting."}))
		say(Object{"type": "result", "subtype": "error_max_budget_usd", "is_error": true, "terminal_reason": "budget_exhausted",
			"errors": []string{"Reached maximum budget ($15)"}})
		os.Exit(1)
	case "noise":
		fmt.Fprintln(os.Stderr, "a warning")
		end(false, nil)
	default:
		more := Object{}
		if slices.Contains(os.Args, "--json-schema") && brief != "prose" {
			more["structured_output"] = Object{"n": 1}
		}
		end(brief == "fail", more)
	}
}

func fakePi() {
	brief := noteCall()
	fmt.Fprintln(os.Stderr, "Warning: No project session found with id x; creating a new session with that id.\na real problem")
	say(Object{"type": "session"})
	if brief == "hold" {
		hold(syscall.SIGTERM)
		os.Exit(143)
	}
	message := Object{"role": "assistant", "stopReason": "stop"}
	answer := "did " + brief
	if text, _, found := strings.Cut(brief, "\n\nYour last message must be only JSON"); found {
		answer = text
	}
	if brief == "fail" {
		message["stopReason"], message["errorMessage"] = "error", "no such model"
	} else {
		message["content"] = []Object{{"type": "thinking", "thinking": "hm"}, {"type": "text", "text": answer}}
	}
	say(Object{"type": "message_end", "message": Object{"role": "user", "content": "plain text"}})
	say(Object{"type": "message_end", "message": message})
	say(Object{"type": "agent_settled", "aborted": false})
}

// fakeACP speaks version 2, or 1 when its first argument says so.
func fakeACP() {
	v1 := len(os.Args) > 1 && os.Args[1] == "v1"
	var mu sync.Mutex
	send := func(value Object) {
		mu.Lock()
		defer mu.Unlock()
		value["jsonrpc"] = "2.0"
		say(value)
	}
	tell := func(session string, update Object) {
		send(Object{"method": "session/update", "params": Object{"sessionId": session, "update": update}})
	}
	message := func(id, text string) Object {
		return Object{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": acp.Block{Type: "text", Text: text}}
	}
	state := func(state string, work ...Object) Object {
		if work == nil {
			work = []Object{}
		}
		return Object{"sessionUpdate": "state_update", "state": state, "stopReason": "end_turn", "background": work}
	}
	answers := make(chan json.RawMessage, 1)
	cancelled := make(chan struct{}, 1)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		file, _ := os.OpenFile(os.Getenv("HENCH_TEST_CALLS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		fmt.Fprintln(file, in.Text())
		file.Close()
		var ask struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []acp.Block
			}
		}
		_ = json.Unmarshal(in.Bytes(), &ask)
		id := ask.Params.SessionID
		reply := func(result Object) { send(Object{"id": ask.ID, "result": result}) }
		switch ask.Method {
		case "":
			answers <- ask.Result
		case "initialize":
			if v1 {
				reply(Object{"protocolVersion": 1, "agentCapabilities": Object{"loadSession": true}})
			} else {
				reply(Object{"protocolVersion": 2, "info": Object{}})
			}
		case "session/new":
			reply(Object{"sessionId": "given", "configOptions": []Object{
				{"configId": "llm", "category": "model"}, {"configId": "depth", "category": "thought_level"},
			}})
		case "session/load", "session/resume":
			tell(id, message("old", "history"))
			reply(Object{})
		case "session/cancel":
			cancelled <- struct{}{}
		case "session/prompt":
			brief := ownPart(ask.Params.Prompt[0].Text)
			go func() {
				if v1 {
					tell(id, Object{"sessionUpdate": "tool_call", "toolCallId": "1", "title": "ls", "kind": "execute", "status": "completed"})
					tell(id, Object{"sessionUpdate": "agent_message_chunk", "content": acp.Block{Type: "text", Text: "did "}})
					tell(id, Object{"sessionUpdate": "agent_message_chunk", "content": acp.Block{Type: "text", Text: brief}})
					reply(Object{"stopReason": "end_turn"})
					return
				}
				reply(Object{"messageId": "u"})
				tell(id, state("running"))
				switch brief {
				case "die":
					os.Exit(3)
				case "hold":
					<-cancelled
					end := state("idle")
					end["stopReason"] = "cancelled"
					tell(id, end)
					return
				case "ask":
					send(Object{"id": 77, "method": "session/request_permission", "params": Object{
						"sessionId": id, "title": "Run rm", "options": []Object{
							{"optionId": "yes", "kind": "allow_once"}, {"optionId": "no", "kind": "reject_once"},
						},
					}})
					tell(id, message("a", string(<-answers)))
				case "forget":
					tell(id, message("a", "SERVING"))
					tell(id, state("idle", Object{"type": "terminal", "terminalId": "t"}))
					return
				case "background":
					tell(id, message("a", "STARTED"))
					tell(id, state("idle", Object{"type": "terminal", "terminalId": "t"}))
					time.Sleep(3500 * time.Millisecond)
					tell(id, state("idle"))
					time.Sleep(300 * time.Millisecond)
					tell(id, state("running"))
					tell(id, message("b", "WOKEN"))
				default:
					tell("another", message("s", "a subagent's"))
					tell(id, message("a", "did "+brief))
				}
				tell(id, state("idle"))
			}()
		default:
			reply(Object{})
		}
	}
}
