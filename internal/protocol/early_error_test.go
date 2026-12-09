package protocol

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEarlyResponsesFailureHasUniqueID(t *testing.T) {
	ids := map[string]bool{}
	for range 2 {
		w := httptest.NewRecorder()
		_, _, err := TranscodeStream(context.Background(), w, strings.NewReader("data: {\"error\":{\"message\":\"all providers are busy\",\"type\":\"server_error\"}}\n\n"), Chat, Responses, "deepseek-v4.1-flash")
		if err == nil {
			t.Fatal("upstream error reported as success")
		}
		for _, line := range strings.Split(w.Body.String(), "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event struct {
				Type     string `json:"type"`
				Response struct {
					ID    string `json:"id"`
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"response"`
			}
			if err := json.Unmarshal([]byte(line[6:]), &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != "response.failed" || len(event.Response.ID) <= 5 || ids[event.Response.ID] || event.Response.Error.Message != "all providers are busy" {
				t.Fatal(line)
			}
			ids[event.Response.ID] = true
		}
	}
	if len(ids) != 2 {
		t.Fatal("missing failed responses")
	}
}
