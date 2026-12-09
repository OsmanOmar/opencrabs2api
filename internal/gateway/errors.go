package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"opencrabs2api/internal/upstream"
)

func (g *Gateway) upstreamDetail(resp *http.Response) string {
	raw, err := upstream.ReadLimited(resp.Body, 64<<10)
	if err != nil {
		return ""
	}
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	detail := ""
	if json.Unmarshal(raw, &body) == nil {
		var envelope struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body.Error, &envelope) == nil {
			detail = envelope.Message
		}
		if detail == "" {
			_ = json.Unmarshal(body.Error, &detail)
		}
		if detail == "" {
			detail = body.Message
		}
	} else if !strings.Contains(string(raw), "<") {
		detail = string(raw)
	}
	secrets := append([]string{}, g.cfg.ServerKeys...)
	if resp.Request != nil {
		secrets = append(secrets, strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer "))
	}
	for _, secret := range secrets {
		if secret != "" {
			detail = strings.ReplaceAll(detail, secret, "[redacted]")
		}
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if len(detail) > 1000 {
		detail = detail[:1000] + "…"
	}
	return detail
}
