package rig

// Claude's own events, as `claude --output-format stream-json` prints them.

func Said(parts ...Object) Object {
	return Object{"type": "assistant", "message": Object{"content": parts}}
}
func Text(text string) Object { return Said(Object{"type": "text", "text": text}) }
func Use(id, name string, input Object) Object {
	return Said(Object{"type": "tool_use", "id": id, "name": name, "input": input})
}
func Bash(id, command string) Object { return Use(id, "Bash", Object{"command": command}) }
func Answered(id, content string) Object {
	return Object{"type": "user", "message": Object{"content": []Object{{"type": "tool_result", "tool_use_id": id, "content": content}}}}
}
func Refused(id, content string) Object {
	return Object{"type": "user", "message": Object{"content": []Object{{"type": "tool_result", "tool_use_id": id, "is_error": true, "content": content}}}}
}
