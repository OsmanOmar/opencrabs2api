package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"opencrabs2api/internal/jsonutil"
)

type nativeToolInput struct {
	initial   any
	arguments strings.Builder
}

func validToolObject(raw []byte) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && json.Valid(raw)
}

// Do not emit a tool's closing block when its arguments are incomplete or a
// non-object. Some clients use permissive partial-JSON parsing while streaming;
// closing a malformed call can otherwise turn truncation into tool execution.
func (s *nativeStreamState) validateToolEvent(typ string, item map[string]any) error {
	index := jsonutil.IntAt(item, "index")
	switch typ {
	case "content_block_start":
		block := jsonutil.MapAt(item, "content_block")
		blockType := jsonutil.StringAt(block, "type")
		if blockType != "tool_use" && blockType != "server_tool_use" {
			return nil
		}
		if jsonutil.StringAt(block, "id") == "" || strings.TrimSpace(jsonutil.StringAt(block, "name")) == "" {
			return fmt.Errorf("upstream tool_use at index %d has no ID or name", index)
		}
		if s.tools == nil {
			s.tools = map[int]*nativeToolInput{}
		}
		if s.tools[index] != nil {
			return fmt.Errorf("duplicate open tool_use at index %d", index)
		}
		initial, _ := json.Marshal(block["input"])
		s.argumentBytes += len(initial)
		if len(s.tools) >= 1024 || s.argumentBytes > maxSSEFrame {
			return fmt.Errorf("upstream exceeded active tool or argument limit")
		}
		s.tools[index] = &nativeToolInput{initial: block["input"]}
	case "content_block_delta":
		delta := jsonutil.MapAt(item, "delta")
		if jsonutil.StringAt(delta, "type") != "input_json_delta" {
			return nil
		}
		tool := s.tools[index]
		if tool == nil {
			return fmt.Errorf("tool argument delta before tool_use at index %d", index)
		}
		fragment, ok := delta["partial_json"].(string)
		if !ok {
			return fmt.Errorf("tool argument delta at index %d is not a string", index)
		}
		s.argumentBytes += len(fragment)
		if s.argumentBytes > maxSSEFrame {
			return fmt.Errorf("streamed tool arguments exceed 16 MiB")
		}
		tool.arguments.WriteString(fragment)
	case "content_block_stop":
		tool := s.tools[index]
		if tool == nil {
			return nil
		}
		raw := []byte(tool.arguments.String())
		if len(raw) == 0 {
			raw, _ = json.Marshal(tool.initial)
		}
		if !validToolObject(raw) {
			return fmt.Errorf("upstream tool_use at index %d ended with invalid JSON object arguments", index)
		}
		delete(s.tools, index)
	case "message_stop":
		if len(s.tools) != 0 {
			return fmt.Errorf("upstream ended before closing all tool_use blocks")
		}
	}
	return nil
}
