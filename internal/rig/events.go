package rig

// Claude's own events, as `claude --output-format stream-json` prints them.

// Said is a message with these parts.
func Said(parts ...Object) Object {
	return Object{"type": "assistant", "message": Object{"content": parts}}
}

// Text is a message with only text.
func Text(text string) Object { return Said(Object{"type": "text", "text": text}) }

// Use is a tool call.
func Use(id, name string, input Object) Object {
	return Said(Object{"type": "tool_use", "id": id, "name": name, "input": input})
}

// Bash is a call that runs a command.
func Bash(id, command string) Object { return Use(id, "Bash", Object{"command": command}) }

// Answered is a call's result.
func Answered(id, content string) Object {
	return Object{"type": "user", "message": Object{"content": []Object{{"type": "tool_result", "tool_use_id": id, "content": content}}}}
}

// Refused is a call's error.
func Refused(id, content string) Object {
	return Object{"type": "user", "message": Object{"content": []Object{{"type": "tool_result", "tool_use_id": id, "is_error": true, "content": content}}}}
}
