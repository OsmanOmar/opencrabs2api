package httpx

import (
	"net/http"
	"strings"
)

// Connection can nominate arbitrary extension headers as hop-by-hop.
func HopHeaders(h http.Header) map[string]bool {
	out := map[string]bool{}
	for _, line := range h.Values("Connection") {
		for _, name := range strings.Split(line, ",") {
			out[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	return out
}
