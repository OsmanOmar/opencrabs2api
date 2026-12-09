package gateway

import "strings"

// OpenCrabs' current DeepSeek provider has its own wire controls. Map the
// three client protocols to the same low/high/max ladder used by OpenCrabs.
func normalizeThinking(body map[string]any) {
	model, _ := body["model"].(string)
	if !strings.Contains(strings.ToLower(model), "deepseek") {
		return
	}
	effort, _ := body["reasoning_effort"].(string)
	effort = strings.ToLower(strings.TrimSpace(effort))
	thinking, _ := body["thinking"].(map[string]any)
	disabled := effort == "none" || effort == "off" || effort == "disabled" || body["enable_thinking"] == false || thinking["type"] == "disabled"
	delete(body, "enable_thinking")
	if disabled {
		body["thinking"] = map[string]any{"type": "disabled"}
		delete(body, "reasoning_effort")
		return
	}
	if effort == "" && thinking == nil {
		return
	}
	switch effort {
	case "low", "high", "max":
	case "minimal":
		effort = "low"
	case "ultra":
		effort = "max"
	default:
		effort = "high"
	}
	body["thinking"] = map[string]any{"type": "enabled"}
	body["reasoning_effort"] = effort
}
