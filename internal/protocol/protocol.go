// Package protocol converts request bodies, response bodies and SSE streams
// between the OpenAI Chat Completions, OpenAI Responses and Anthropic Messages
// protocols through a shared bridge model.
package protocol

// Protocol names the wire protocol of a client-facing endpoint or of an
// upstream model.
type Protocol string

// The protocol constants name the wire protocol of a client endpoint or an
// upstream model, and each is both: the gateway serves a request in the
// client's protocol and speaks the route's protocol upstream, converting
// between the two when they differ. Chat is OpenAI Chat Completions, Responses
// is OpenAI Responses, and Anthropic is Anthropic Messages.
const (
	Chat      Protocol = "chat"
	Responses Protocol = "responses"
	Anthropic Protocol = "anthropic"
)

// Valid reports whether p is one of the protocols defined above.
func Valid(p Protocol) bool {
	return p == Chat || p == Responses || p == Anthropic
}

// Path returns the endpoint path that serves a protocol, relative to an API
// base. The gateway's own routes and the upstream endpoints share these
// paths. An unknown protocol gets the Chat path.
func Path(protocol Protocol) string {
	switch protocol {
	case Responses:
		return "/v1/responses"
	case Anthropic:
		return "/v1/messages"
	default:
		return "/v1/chat/completions"
	}
}
