package gateway

// This file ports opencode v2.4.6's automatic media and payload recovery
// ("Automatic media and payload recovery", changelog v2.4.6) to the gateway.
// The upstream pieces are:
//
//   - packages/ai/src/provider-error.ts: classify a provider rejection as
//     media-limit, payload-too-large or context-overflow.
//   - packages/core/src/session/media-limit.ts: learn per-route and per-session
//     media count / inline byte caps from real rejections, with trigger/target
//     hysteresis (~25% headroom) so following turns keep the provider cache warm.
//   - packages/core/src/session/runner/model-request*.ts: boundMedia replaces
//     the oldest media parts with a note; the session runner retries the step
//     with the trimmed request before falling back to compaction, at most
//     MAX_MEDIA_RECOVERIES times.
//
// The behavior is copied deliberately: a rejection that names a media count
// becomes a numeric cap, a payload-size rejection halves the session's inline
// media byte budget, and the request is re-sent with the oldest media first
// replaced by an explanatory text note. Only when trimming cannot shrink the
// request any further does the upstream error reach the client (which is what
// triggers client-side compaction).
//
// Deviations from the TypeScript source are marked "PORT NOTE" below.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"opencrabs2api/internal/jsonutil"
	"opencrabs2api/internal/upstream"
)

// maxMediaRecoveries mirrors MAX_MEDIA_RECOVERIES in the opencode session runner.
const maxMediaRecoveries = 4

// imageRemovedText is opencode's IMAGE_REMOVED note, verbatim.
const imageRemovedText = "[This image was removed to reduce the request size and is no longer visible. Do not make claims about its contents from memory. If needed, retrieve it again with an available tool or ask the user to attach it again.]"

const (
	maxMediaRoutes   = 256
	maxMediaSessions = 1024
)

type mediaKind string

const (
	mediaImage mediaKind = "image"
	mediaPDF   mediaKind = "pdf"
	mediaVideo mediaKind = "video"
	mediaAudio mediaKind = "audio"
)

// mediaKindOrder matches MediaLimit.KINDS.
var mediaKindOrder = []mediaKind{mediaImage, mediaPDF, mediaVideo, mediaAudio}

type failureClass int

const (
	failureUnknown failureClass = iota
	failureContextOverflow
	failurePayloadTooLarge
	failureMediaLimit
)

// upstreamFailure is the part of classifyProviderFailure this gateway uses.
type upstreamFailure struct {
	Class   failureClass
	Message string
}

var (
	providerCodePattern = regexp.MustCompile(`"(?:code|type|error_type)"\s*:\s*"([^"]*)"`)
	throttlingCodes     = codeSet("throttlingexception")
	mediaLimitCodes     = codeSet("too_many_images", "too_many_videos", "too_many_pdfs", "too_many_audios")
	requestTooLargeCode = codeSet("request_too_large")
	contextLengthCodes  = codeSet("context_length_exceeded")
	contextWindowCodes  = codeSet("model_context_window_exceeded")
	emptyResponseText   = regexp.MustCompile(`(?i)^4(?:00|13)\s*(?:status code)?\s*\(no body\)`)
)

func codeSet(codes ...string) map[string]bool {
	set := make(map[string]bool, len(codes))
	for _, code := range codes {
		set[code] = true
	}
	return set
}

// payloadTooLargePatterns is provider-error.ts's payloadPatterns, verbatim.
var payloadTooLargePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)request entity too large`),
	regexp.MustCompile(`(?i)payload too large`),
	regexp.MustCompile(`(?i)request too large`),
	regexp.MustCompile(`(?i)\bdecoded body exceeds \d+ bytes\b`),
	regexp.MustCompile(`(?i)\brequest bodies must be at most \d+(?:\.\d+)?\s*(?:b|bytes|kb|kib|mb|mib|gb|gib)\b`),
	regexp.MustCompile(`(?i)\bmessage size \(\d+ bytes\) exceeds [\d.]+\s*mb limit\b`),
	regexp.MustCompile(`(?i)\brequest body(?: is)? too large\b`),
	regexp.MustCompile(`(?i)\brequest size exceeds the limit of\b`),
	regexp.MustCompile(`(?i)\bexceeds the body size limit\b`),
	regexp.MustCompile(`(?i)\brequest exceeds the maximum (?:size|number of bytes)\b`),
}

// mediaLimitPattern is one mediaLimitPatterns entry. opencode uses lookaheads
// such as (?!\s*(?:pages?|tokens?|pixels?|px|bytes?)); Go's regexp (RE2) does
// not support lookahead, so the same guard is applied by matching the phrase
// and then testing the text that follows the guarded group.
//
// PORT NOTE: guardAt is the submatch whose end the lookahead followed; 0 means
// the end of the whole match. Pattern 5's guard sits after a mid-pattern group.
type mediaLimitPattern struct {
	re      *regexp.Regexp
	guardAt int
	guard   *regexp.Regexp
}

var notMediaSizeUnits = `^\s*(?:pages?|tokens?|pixels?|px|bytes?)`

var mediaLimitPatterns = []mediaLimitPattern{
	{re: regexp.MustCompile(`(?i)\btoo many (?:images?|pdfs?|videos?|audios?|media files?)\b`), guard: regexp.MustCompile(notMediaSizeUnits)},
	{re: regexp.MustCompile(`(?i)\btoo much media\b`)},
	{re: regexp.MustCompile(`(?i)\b(?:image|pdf|video|audio) count exceeds (?:the )?(?:max(?:imum)?|limit)\b`)},
	{re: regexp.MustCompile(`(?i)\brequest contains \d+ (?:images?|pdfs?|videos?|audios?),?\s*exceeding (?:the )?(?:max(?:imum)?|limit)\b`)},
	{
		re:      regexp.MustCompile(`(?i)\b(?:total )?number of (?:the )?(?:input )?(images?|pdfs?|videos?|audios?)\b.{0,20}\bexceeds?\b.{0,25}\b(?:max(?:imum)?|limit)\b`),
		guardAt: 1,
		guard:   regexp.MustCompile(notMediaSizeUnits),
	},
	{re: regexp.MustCompile(`(?i)\bexceed(?:s|ed|ing) (?:the )?max(?:imum)? (?:allowed )?(?:number|count) of (?:images?|pdfs?|videos?|audios?)\b`), guard: regexp.MustCompile(notMediaSizeUnits)},
	{
		re:    regexp.MustCompile(`(?i)\bat most \d+ (?:new )?(?:image|pdf|video|audio)(?:s|\(s\))?\b`),
		guard: regexp.MustCompile(`^\s*(?:pixels?|px|mb|mib|kb|kib|gb|gib|bytes?|pages?|tokens?)`),
	},
	{re: regexp.MustCompile(`(?i)\b(?:images?|pdfs?|videos?|audios?) exceed(?:s|ed)? the api limit\b`)},
	{re: regexp.MustCompile(`(?i)\ba request may include (?:one|\d+) (?:images?|pdfs?|videos?|audios?)\b`)},
}

// contextOverflowPatterns is provider-error.ts's patterns list, verbatim.
var contextOverflowPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)prompt is too long`),
	regexp.MustCompile(`(?i)input is too long for (?:the )?(?:requested|selected) model`),
	regexp.MustCompile(`(?i)too large for the model'?s configured input limit`),
	regexp.MustCompile(`(?i)input tokens exceeds? the model'?s? context limit`),
	regexp.MustCompile(`(?i)exceeded this model context window limit`),
	regexp.MustCompile(`(?i)exceeds the context window`),
	regexp.MustCompile(`(?i)exceeds (?:the )?(?:model'?s )?maximum context length(?: of [\d,]+ tokens?|\s*\([\d,]+\))`),
	regexp.MustCompile(`(?i)input token count.*exceeds the maximum`),
	regexp.MustCompile(`(?i)number of input tokens exceeds maximum length`),
	regexp.MustCompile(`(?i)tokens in request more than max tokens allowed`),
	regexp.MustCompile(`(?i)maximum prompt length is \d+`),
	regexp.MustCompile(`(?i)reduce the length of the messages`),
	regexp.MustCompile(`(?i)requested input length \d+ exceeds maximum input length`),
	regexp.MustCompile(`(?i)maximum context length is \d+ tokens`),
	regexp.MustCompile(`(?i)exceeds (?:the )?maximum allowed input length of [\d,]+ tokens?`),
	regexp.MustCompile(`(?i)input(?: \(\d+ tokens\))? is longer than the model'?s context length`),
	regexp.MustCompile(`(?i)exceeds the limit of \d+`),
	regexp.MustCompile(`(?i)exceeds the available context size`),
	regexp.MustCompile(`(?i)greater than the context length`),
	regexp.MustCompile("(?i)`inputs` tokens \\+ `max_new_tokens` must be <= \\d+"),
	regexp.MustCompile(`(?i)context window exceeds limit`),
	regexp.MustCompile(`(?i)context window exceeded`),
	regexp.MustCompile(`(?i)exceeded model token limit`),
	regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded`),
	regexp.MustCompile(`(?i)context length is only \d+ tokens`),
	regexp.MustCompile(`(?i)input length.*exceeds.*context length`),
	regexp.MustCompile(`(?i)prompt (?:too long|exceeds max length|超长)`),
	regexp.MustCompile(`(?i)too large for model with \d+ maximum context length`),
	regexp.MustCompile(`(?i)prompt has [\d,]+ tokens?, but the configured context size is [\d,]+ tokens?`),
	regexp.MustCompile(`(?i)model_context_window_exceeded`),
	regexp.MustCompile(`(?i)range of input length should be`),
	regexp.MustCompile(`(?i)too many tokens`),
	regexp.MustCompile(`(?i)token limit exceeded`),
}

// contextOverflowExclusions is provider-error.ts's exclusions list. Note the
// two negative lookbehinds in QUOTA_TEXT are not ported because that text is
// only consulted on 429, which this gateway does not recover from.
var contextOverflowExclusions = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(?:throttling error|service unavailable):`),
	regexp.MustCompile(`(?i)rate limit`),
	regexp.MustCompile(`(?i)too many requests`),
	regexp.MustCompile(`(?i)\brequest size exceeds the limit of\b`),
	regexp.MustCompile(`(?i)\brequest bodies must be at most\b`),
	regexp.MustCompile(`(?i)max[_ ]tokens must be less than`),
	regexp.MustCompile(`(?i)too many tokens(?: per day)?, please wait`),
}

var scopedCapPattern = regexp.MustCompile(`(?i)\bper (?:turn|message)\b`)

var mediaKindPatterns = []struct {
	kind    mediaKind
	pattern *regexp.Regexp
}{
	{mediaPDF, regexp.MustCompile(`(?i)\bpdfs?\b|\bdocuments?\b|\btoo_many_pdfs\b`)},
	{mediaVideo, regexp.MustCompile(`(?i)\bvideos?\b|\btoo_many_videos\b`)},
	{mediaAudio, regexp.MustCompile(`(?i)\baudios?\b|\btoo_many_audios\b`)},
	{mediaImage, regexp.MustCompile(`(?i)\bimages?\b|\btoo_many_images\b`)},
}

// mediaMaxCountPatterns is MAX_COUNT_PATTERNS, verbatim. Every pattern's first
// capture group is the cap.
var mediaMaxCountPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bmax(?:imum)?(?:\s+allowed)?(?:\s+(?:number\s+of\s+)?(?:images?|pdfs?|documents?|videos?|audios?))?(?:\s+for\s+model\s+\S+)?(?:\s+(?:of|is))?(?:\s*:\s*|\s*\(\s*|\s+)(\d+)\b`),
	regexp.MustCompile(`(?i)\bat most (\d+) (?:new )?(?:image|pdf|document|video|audio)(?:s|\(s\))?\b`),
	regexp.MustCompile(`(?i)\b(?:\d+|images?|pdfs?|documents?|pages?|videos?|audios?)\s*>\s*(\d+)\b`),
	regexp.MustCompile(`(?i)\blimit\s*(?:of\s+|\(\s*)(\d+)\b`),
	regexp.MustCompile(`(?i)\bmay include (one|\d+) (?:images?|pdfs?|documents?|videos?|audios?)\b`),
}

// classifyUpstreamFailure ports classifyProviderFailure's ordering for the three
// classes the recovery loop acts on. Anything else is failureUnknown: the
// gateway forwards it untouched.
func classifyUpstreamFailure(status int, body []byte) upstreamFailure {
	message := providerErrorMessage(body)
	var text string
	if message != "" {
		text = message + "\n"
	}
	text += string(body)
	codes := providerCodes(text)
	throttlingCode := hasCode(codes, throttlingCodes)
	clientScoped := status == 0 || (status >= 400 && status < 500)
	mediaStatus := status == 0 || status == 400 || status == 413 || status == 422

	if mediaStatus && !throttlingCode && (hasCode(codes, mediaLimitCodes) || isMediaLimitText(text)) {
		return upstreamFailure{Class: failureMediaLimit, Message: message}
	}
	// Explicit byte-size failures are checked before context-overflow so gateways
	// that wrap a body cap in context_length_exceeded (Console's 64 MiB 413) or
	// request_too_large (Anthropic's 32 MB 413) trim inline media before falling
	// back to compaction. Bare 413 stays below so token-count 413s still classify
	// as context-overflow.
	if status != 429 && !throttlingCode && (hasCode(codes, requestTooLargeCode) || isPayloadTooLargeText(text)) {
		return upstreamFailure{Class: failurePayloadTooLarge, Message: message}
	}
	if clientScoped && (hasCode(codes, contextLengthCodes) || hasCode(codes, contextWindowCodes) ||
		(status != 429 && !throttlingCode && isContextOverflowText(text))) {
		return upstreamFailure{Class: failureContextOverflow, Message: message}
	}
	// Bare 413 stays after context-overflow so token-based 413s do not look like
	// body-size 413s.
	if status == 413 {
		return upstreamFailure{Class: failurePayloadTooLarge, Message: message}
	}
	return upstreamFailure{Class: failureUnknown, Message: message}
}

func hasCode(codes []string, set map[string]bool) bool {
	for _, code := range codes {
		if set[code] {
			return true
		}
	}
	return false
}

func providerCodes(text string) []string {
	var codes []string
	for _, match := range providerCodePattern.FindAllStringSubmatch(text, -1) {
		codes = append(codes, strings.ToLower(match[1]))
	}
	return codes
}

// providerErrorMessage ports providerErrorMessage's decodeMessage layouts.
func providerErrorMessage(body []byte) string {
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	if errObject, ok := object["error"].(map[string]any); ok {
		if message := strings.TrimSpace(jsonutil.StringAt(errObject, "message")); message != "" {
			return message
		}
	}
	if message, ok := object["error"].(string); ok && strings.TrimSpace(message) != "" {
		return message
	}
	for _, key := range []string{"message", "Message", "detail"} {
		if message, ok := object[key].(string); ok && strings.TrimSpace(message) != "" {
			return message
		}
	}
	if errors, ok := object["errors"].([]any); ok && len(errors) > 0 {
		if first, ok := errors[0].(map[string]any); ok {
			if message := strings.TrimSpace(jsonutil.StringAt(first, "message")); message != "" {
				return message
			}
		}
	}
	return ""
}

func isPayloadTooLargeText(text string) bool {
	for _, pattern := range payloadTooLargePatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

func isMediaLimitText(text string) bool {
	for _, pattern := range mediaLimitPatterns {
		match := pattern.re.FindStringSubmatchIndex(text)
		if match == nil {
			continue
		}
		if pattern.guard != nil {
			end := match[1]
			if pattern.guardAt > 0 && 2*pattern.guardAt+1 < len(match) && match[2*pattern.guardAt+1] >= 0 {
				end = match[2*pattern.guardAt+1]
			}
			if pattern.guard.MatchString(text[end:]) {
				continue
			}
		}
		return true
	}
	return false
}

func isContextOverflowText(text string) bool {
	for _, pattern := range contextOverflowExclusions {
		if pattern.MatchString(text) {
			return false
		}
	}
	for _, pattern := range contextOverflowPatterns {
		if pattern.MatchString(text) {
			return true
		}
	}
	return emptyResponseText.MatchString(text)
}

// parseMediaCountLimit ports MediaLimit.parseMediaCountLimit.
func parseMediaCountLimit(message string) mediaCountLimit {
	var kinds []mediaKind
	for _, entry := range mediaKindPatterns {
		if entry.pattern.MatchString(message) {
			kinds = append(kinds, entry.kind)
		}
	}
	if len(kinds) == 0 {
		kinds = append(kinds, mediaKindOrder...)
	}
	for _, pattern := range mediaMaxCountPatterns {
		match := pattern.FindStringSubmatch(message)
		if match == nil {
			continue
		}
		raw := match[1]
		if raw == "" {
			continue
		}
		if strings.EqualFold(raw, "one") {
			return mediaCountLimit{kinds: kinds, max: 1, hasMax: true}
		}
		if value, err := strconv.Atoi(raw); err == nil {
			return mediaCountLimit{kinds: kinds, max: value, hasMax: true}
		}
	}
	return mediaCountLimit{kinds: kinds}
}

type mediaCountLimit struct {
	kinds  []mediaKind
	max    int
	hasMax bool
}

type mediaWindow struct {
	Trigger int
	Target  int
}

type mediaBounds struct {
	Counts     map[mediaKind]mediaWindow
	TotalBytes *mediaWindow
}

// mediaLimits ports the MediaLimit service: per-route explicit count caps and
// per-(session, route) halving caps and inline byte caps.
type mediaLimits struct {
	mu          sync.Mutex
	routeCounts map[string]map[mediaKind]mediaWindow
	sessions    map[string]map[string]*mediaBounds
}

func (m *mediaLimits) bounds(session, route string) *mediaBounds {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.boundsLocked(session, route)
}

func (m *mediaLimits) boundsLocked(session, route string) *mediaBounds {
	var sessionBounds *mediaBounds
	if byRoute := m.sessions[session]; byRoute != nil {
		sessionBounds = byRoute[route]
	}
	counts := m.routeCounts[route]
	var totalBytes *mediaWindow
	if sessionBounds != nil {
		counts = mergeMediaCounts(counts, sessionBounds.Counts)
		totalBytes = sessionBounds.TotalBytes
	}
	if counts == nil && totalBytes == nil {
		return nil
	}
	return &mediaBounds{Counts: counts, TotalBytes: totalBytes}
}

func mergeMediaCounts(route, session map[mediaKind]mediaWindow) map[mediaKind]mediaWindow {
	if route == nil {
		return session
	}
	if session == nil {
		return route
	}
	merged := make(map[mediaKind]mediaWindow, len(route)+len(session))
	for kind, window := range route {
		merged[kind] = window
	}
	for kind, window := range session {
		existing, ok := merged[kind]
		if !ok || window.Trigger < existing.Trigger {
			merged[kind] = window
		}
	}
	return merged
}

func (m *mediaLimits) recordCountFailure(session, route, message string, sent map[mediaKind]int) bool {
	parsed := parseMediaCountLimit(message)
	m.mu.Lock()
	defer m.mu.Unlock()
	currentRoute := m.routeCounts[route]
	var currentSession map[mediaKind]mediaWindow
	if byRoute := m.sessions[session]; byRoute != nil {
		if bounds := byRoute[route]; bounds != nil {
			currentSession = bounds.Counts
		}
	}
	// Explicit per-request caps are shared per route; fallback halving and
	// per-turn/per-message caps stay scoped to (session, route).
	shareAcrossRoute := parsed.hasMax && !scopedCapPattern.MatchString(message)
	nextRoute := currentRoute
	nextSession := currentSession
	willShrink := false
	for _, kind := range parsed.kinds {
		count := sent[kind]
		if count == 0 {
			continue
		}
		prev := math.MaxInt
		if window, ok := currentRoute[kind]; ok && window.Trigger < prev {
			prev = window.Trigger
		}
		if window, ok := currentSession[kind]; ok && window.Trigger < prev {
			prev = window.Trigger
		}
		update, ok := nextMediaCap(count, parsed, prev)
		if !ok {
			continue
		}
		willShrink = true
		if update.reuse {
			continue
		}
		window := mediaWindowFor(update.cap)
		if update.explicit && shareAcrossRoute {
			nextRoute = cloneMediaWindows(nextRoute)
			nextRoute[kind] = window
		} else {
			nextSession = cloneMediaWindows(nextSession)
			nextSession[kind] = window
		}
	}
	if !willShrink {
		return false
	}
	if nextRoute != nil {
		if m.routeCounts == nil {
			m.routeCounts = make(map[string]map[mediaKind]mediaWindow)
		}
		if _, exists := m.routeCounts[route]; !exists && len(m.routeCounts) >= maxMediaRoutes {
			m.routeCounts = make(map[string]map[mediaKind]mediaWindow)
		}
		m.routeCounts[route] = nextRoute
	}
	if nextSession != nil {
		m.setSessionLocked(session, route, mediaBounds{Counts: nextSession})
	}
	return true
}

func (m *mediaLimits) recordPayloadFailure(session, route string, sentBytes int) bool {
	if sentBytes <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	trigger := sentBytes - 1
	if byRoute := m.sessions[session]; byRoute != nil {
		if bounds := byRoute[route]; bounds != nil && bounds.TotalBytes != nil && bounds.TotalBytes.Trigger-1 < trigger {
			trigger = bounds.TotalBytes.Trigger - 1
		}
	}
	if trigger < 0 {
		return false
	}
	m.setSessionLocked(session, route, mediaBounds{TotalBytes: &mediaWindow{Trigger: trigger, Target: trigger / 2}})
	return true
}

// clearSession ports clearSession: after compaction shrinks a session's history
// its learned caps are dropped.
func (m *mediaLimits) clearSession(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, session)
}

func (m *mediaLimits) setSessionLocked(session, route string, patch mediaBounds) {
	if m.sessions == nil {
		m.sessions = make(map[string]map[string]*mediaBounds)
	}
	byRoute := m.sessions[session]
	if byRoute == nil {
		if len(m.sessions) >= maxMediaSessions {
			m.sessions = make(map[string]map[string]*mediaBounds)
		}
		byRoute = make(map[string]*mediaBounds)
		m.sessions[session] = byRoute
	}
	current := byRoute[route]
	if current == nil {
		current = &mediaBounds{}
		byRoute[route] = current
	}
	if patch.Counts != nil {
		current.Counts = patch.Counts
	}
	if patch.TotalBytes != nil {
		current.TotalBytes = patch.TotalBytes
	}
}

func cloneMediaWindows(windows map[mediaKind]mediaWindow) map[mediaKind]mediaWindow {
	clone := make(map[mediaKind]mediaWindow, len(windows)+1)
	for kind, window := range windows {
		clone[kind] = window
	}
	return clone
}

type mediaCapUpdate struct {
	reuse    bool
	explicit bool
	cap      int
}

// nextMediaCap ports MediaLimit.nextCap.
func nextMediaCap(count int, parsed mediaCountLimit, prev int) (mediaCapUpdate, bool) {
	// Another concurrent session may have already lowered the route cap below
	// what this request sent.
	if prev < count && (!parsed.hasMax || parsed.max >= prev) {
		return mediaCapUpdate{reuse: true}, true
	}
	if parsed.hasMax && parsed.max < count && parsed.max < prev {
		return mediaCapUpdate{explicit: true, cap: parsed.max}, true
	}
	var halved int
	ok := false
	if count <= 1 {
		if parsed.hasMax && parsed.max == 0 && prev > 0 {
			halved, ok = 0, true
		}
	} else {
		smallest := count
		if prev < smallest {
			smallest = prev
		}
		halved = smallest / 2
		if halved < 1 {
			halved = 1
		}
		ok = true
	}
	if !ok || halved >= prev {
		return mediaCapUpdate{}, false
	}
	return mediaCapUpdate{cap: halved}, true
}

// mediaWindowFor ports toWindow: ~25% headroom below the learned cap.
func mediaWindowFor(trigger int) mediaWindow {
	target := trigger
	if trigger > 1 {
		target = trigger * 3 / 4
		if target < 1 {
			target = 1
		}
	}
	return mediaWindow{Trigger: trigger, Target: target}
}

// mediaSlot is one inline media part, in document (oldest first) order.
type mediaSlot struct {
	part     map[string]any
	kind     mediaKind
	protocol int
	size     int
}

func (s mediaSlot) removedNote() string {
	if s.kind == mediaImage {
		return imageRemovedText
	}
	label := string(s.kind)
	if s.kind == mediaPDF {
		label = "PDF"
	}
	return "[This " + label + " was removed to reduce the request size and is no longer available. Do not make claims about its contents from memory. If needed, retrieve it again with an available tool or ask the user to attach it again.]"
}

// elide replaces the media part with the text part the protocol expects.
func (s mediaSlot) elide() {
	for key := range s.part {
		delete(s.part, key)
	}
	if s.protocol == imageResponses {
		s.part["type"] = "input_text"
	} else {
		s.part["type"] = "text"
	}
	s.part["text"] = s.removedNote()
}

func collectMediaSlots(node any) []mediaSlot {
	var slots []mediaSlot
	var walk func(any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			if slot, ok := mediaSlotOf(typed); ok {
				slots = append(slots, slot)
				return
			}
			// Sort keys so trimming decisions are deterministic.
			keys := make([]string, 0, len(typed))
			for key := range typed {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				walk(typed[key])
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(node)
	return slots
}

func collectMediaSlotsOfKind(node any, kind mediaKind) []mediaSlot {
	slots := collectMediaSlots(node)
	matches := slots[:0]
	for _, slot := range slots {
		if slot.kind == kind {
			matches = append(matches, slot)
		}
	}
	return matches
}

// mediaSlotOf recognizes the Responses, Chat and Anthropic inline media parts.
func mediaSlotOf(part map[string]any) (mediaSlot, bool) {
	switch jsonutil.StringAt(part, "type") {
	case "input_image":
		slot := mediaSlot{part: part, kind: mediaImage, protocol: imageResponses}
		if uri, ok := part["image_url"].(string); ok {
			slot.size = mediaSize(uri)
		} else if object, ok := part["image_url"].(map[string]any); ok {
			slot.size = mediaSize(jsonutil.StringAt(object, "url"))
		}
		return slot, true
	case "input_file":
		slot := mediaSlot{part: part, kind: mediaPDF, protocol: imageResponses}
		if data, ok := part["file_data"].(string); ok {
			slot.size = mediaSize(data)
			slot.kind = kindFromDataURI(data, mediaPDF)
		}
		return slot, true
	case "image_url":
		if object, ok := part["image_url"].(map[string]any); ok {
			slot := mediaSlot{part: part, kind: mediaImage, protocol: imageChat}
			slot.size = mediaSize(jsonutil.StringAt(object, "url"))
			return slot, true
		}
	case "video_url":
		if object, ok := part["video_url"].(map[string]any); ok {
			slot := mediaSlot{part: part, kind: mediaVideo, protocol: imageChat}
			slot.size = mediaSize(jsonutil.StringAt(object, "url"))
			return slot, true
		}
	case "file":
		if object, ok := part["file"].(map[string]any); ok {
			slot := mediaSlot{part: part, kind: mediaPDF, protocol: imageChat}
			data := jsonutil.StringAt(object, "file_data")
			if data != "" {
				slot.size = mediaSize(data)
				slot.kind = kindFromDataURI(data, mediaPDF)
			} else {
				slot.size = mediaSize(jsonutil.StringAt(object, "file_url"))
			}
			return slot, true
		}
	case "input_audio":
		if object, ok := part["input_audio"].(map[string]any); ok {
			data := jsonutil.StringAt(object, "data")
			return mediaSlot{part: part, kind: mediaAudio, protocol: imageChat, size: len(data)}, true
		}
	case "image":
		if source, ok := part["source"].(map[string]any); ok && jsonutil.StringAt(source, "type") == "base64" {
			data := jsonutil.StringAt(source, "data")
			if data != "" {
				return mediaSlot{
					part:     part,
					kind:     kindFromMime(jsonutil.StringAt(source, "media_type"), mediaImage),
					protocol: imageAnthropic,
					size:     len(data),
				}, true
			}
		}
	case "document":
		if source, ok := part["source"].(map[string]any); ok && jsonutil.StringAt(source, "type") == "base64" {
			data := jsonutil.StringAt(source, "data")
			if data != "" {
				return mediaSlot{
					part:     part,
					kind:     kindFromMime(jsonutil.StringAt(source, "media_type"), mediaPDF),
					protocol: imageAnthropic,
					size:     len(data),
				}, true
			}
		}
	}
	return mediaSlot{}, false
}

// mediaSize counts only bytes that travel in the body: inline data URIs and
// bare base64. Remote URLs cost nothing to the upstream body-size estimator.
func mediaSize(value string) int {
	if value == "" {
		return 0
	}
	if strings.HasPrefix(value, "data:") {
		return len(value)
	}
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		return 0
	}
	return len(value)
}

func kindFromDataURI(data string, fallback mediaKind) mediaKind {
	return kindFromMime(dataURIMime(data), fallback)
}

func dataURIMime(data string) string {
	if !strings.HasPrefix(data, "data:") {
		return ""
	}
	rest := data[len("data:"):]
	if end := strings.IndexAny(rest, ";,"); end >= 0 {
		return rest[:end]
	}
	return ""
}

func kindFromMime(mime string, fallback mediaKind) mediaKind {
	lower := strings.ToLower(mime)
	switch {
	case strings.HasPrefix(lower, "image/"):
		return mediaImage
	case lower == "application/pdf":
		return mediaPDF
	case strings.HasPrefix(lower, "audio/"):
		return mediaAudio
	case strings.HasPrefix(lower, "video/"):
		return mediaVideo
	}
	return fallback
}

// mediaBudget packs a byte cap and a count cap for boundCut.
type mediaBudget struct {
	bytes int
	count int
}

var unboundedMediaBudget = math.MaxInt

// boundCut ports the inner loop of model-request's bound(): walk items oldest
// first, keep adding them while inside the trigger window, and when it is
// exceeded keep removing from the front until the target window is met. The
// prefix of removed items therefore only moves every trigger-target items,
// which keeps the provider's prompt cache stable.
func boundCut(sizes []int, trigger, target mediaBudget) int {
	cut := 0
	kept := 0
	for index := 0; index < len(sizes); index++ {
		kept += sizes[index]
		if kept <= trigger.bytes && index+1-cut <= trigger.count {
			continue
		}
		for kept > target.bytes || index+1-cut > target.count {
			kept -= sizes[cut]
			cut++
		}
	}
	return cut
}

func mediaByteTotal(slots []mediaSlot) int {
	total := 0
	for _, slot := range slots {
		total += slot.size
	}
	return total
}

func mediaCounts(slots []mediaSlot) map[mediaKind]int {
	counts := make(map[mediaKind]int, len(mediaKindOrder))
	for _, slot := range slots {
		counts[slot.kind]++
	}
	return counts
}

// applyMediaBounds ports boundMedia: count windows first, then the inline byte
// window over what remains. It returns how many parts it replaced.
func applyMediaBounds(input map[string]any, bounds *mediaBounds) (int, bool) {
	if bounds == nil {
		return 0, false
	}
	elided := 0
	for _, kind := range mediaKindOrder {
		window, ok := bounds.Counts[kind]
		if !ok {
			continue
		}
		slots := collectMediaSlotsOfKind(input, kind)
		if len(slots) == 0 {
			continue
		}
		sizes := make([]int, len(slots))
		for index, slot := range slots {
			sizes[index] = slot.size
		}
		cut := boundCut(
			sizes,
			mediaBudget{bytes: unboundedMediaBudget, count: window.Trigger},
			mediaBudget{bytes: unboundedMediaBudget, count: window.Target},
		)
		for index := 0; index < cut; index++ {
			slots[index].elide()
		}
		elided += cut
	}
	if bounds.TotalBytes != nil {
		slots := collectMediaSlots(input)
		if len(slots) > 0 {
			sizes := make([]int, len(slots))
			for index, slot := range slots {
				sizes[index] = slot.size
			}
			cut := boundCut(
				sizes,
				mediaBudget{bytes: bounds.TotalBytes.Trigger, count: unboundedMediaBudget},
				mediaBudget{bytes: bounds.TotalBytes.Target, count: unboundedMediaBudget},
			)
			for index := 0; index < cut; index++ {
				slots[index].elide()
			}
			elided += cut
		}
	}
	return elided, elided > 0
}

// mediaRecoveryOutcome reports what the retry loop did so the caller can extend
// the diagnostic header.
type mediaRecoveryOutcome struct {
	SentLen int
	Trimmed int
	Retries int
}

var mediaSessionHeaders = []string{
	"x-session-id",
	"session_id",
	"x-conversation-id",
	"conversation_id",
	"x-thread-id",
	"thread_id",
	"x-codex-session-id",
}

// mediaSessionKey approximates opencode's session ID. prompt_cache_key is the
// conversation-scoped value Codex sends on Responses requests; the header and
// metadata fallbacks cover other clients; the API-key scope keeps learned caps
// from leaking between credentials when nothing identifies the session.
func mediaSessionKey(r *http.Request, input map[string]any, scope string) string {
	if key := jsonutil.StringAt(input, "prompt_cache_key"); key != "" {
		return "prompt_cache_key:" + key
	}
	for _, name := range mediaSessionHeaders {
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			return name + ":" + value
		}
	}
	if metadata := jsonutil.MapAt(input, "metadata"); metadata != nil {
		for _, name := range []string{"conversation_id", "session_id", "user_id"} {
			if value := jsonutil.StringAt(metadata, name); value != "" {
				return "metadata." + name + ":" + value
			}
		}
	}
	if value := strings.TrimSpace(r.Header.Get("x-codex-turn-metadata")); value != "" {
		var metadata map[string]any
		if json.Unmarshal([]byte(value), &metadata) == nil {
			for _, name := range []string{"conversation_id", "session_id"} {
				if candidate := jsonutil.StringAt(metadata, name); candidate != "" {
					return "x-codex-turn-metadata." + name + ":" + candidate
				}
			}
		}
	}
	return "scope:" + scope
}

func (g *Gateway) mediaRouteKey(model string) string {
	return "opencrabs/" + model + "/" + g.cfg.BaseURL
}

// doWithMediaRecovery sends a request and, when the upstream rejects it for
// media count or body size, learns a tighter bound, replaces older media with
// notes and retries, at most maxMediaRecoveries times. Non-2xx responses are
// fully buffered and returned with their body reset, because nothing has been
// written to the client yet and a retry may follow.
func (g *Gateway) doWithMediaRecovery(ctx context.Context, method, path string, headers http.Header, raw []byte, input map[string]any, session, route string) (resp *http.Response, out mediaRecoveryOutcome, err error) {
	// Report the bytes of the request actually last sent, even on error paths.
	defer func() { out.SentLen = len(raw) }()
	if bounds := g.media.bounds(session, route); bounds != nil {
		if trimmed, changed := applyMediaBounds(input, bounds); changed {
			encoded, marshalErr := json.Marshal(input)
			if marshalErr != nil {
				return nil, out, marshalErr
			}
			raw = encoded
			out.Trimmed += trimmed
		}
	}
	// lastResp keeps the latest buffered HTTP failure across attempts: if a
	// later attempt dies in transport, the client still gets that real
	// upstream status and body instead of a generic transport error.
	var lastResp *http.Response
	for attempt := 0; ; attempt++ {
		resp, err = g.up.DoWithHeaders(ctx, method, path, bytes.NewReader(raw), headers)
		if err != nil {
			if lastResp != nil {
				return lastResp, out, nil
			}
			return nil, out, err
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, out, nil
		}
		body, readErr := upstream.ReadLimited(resp.Body, 4<<20)
		resp.Body.Close()
		if readErr != nil {
			if lastResp != nil {
				return lastResp, out, nil
			}
			return nil, out, readErr
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		if lastResp != nil {
			lastResp.Body.Close()
		}
		lastResp = resp
		failure := classifyUpstreamFailure(resp.StatusCode, body)
		if attempt >= maxMediaRecoveries {
			return resp, out, nil
		}
		if failure.Class != failureMediaLimit && failure.Class != failurePayloadTooLarge {
			return resp, out, nil
		}
		slots := collectMediaSlots(input)
		recovered := false
		if failure.Class == failureMediaLimit {
			detail := failure.Message
			if len(body) > 0 {
				if detail != "" {
					detail += "\n"
				}
				detail += string(body)
			}
			recovered = g.media.recordCountFailure(session, route, detail, mediaCounts(slots))
		} else {
			recovered = g.media.recordPayloadFailure(session, route, mediaByteTotal(slots))
		}
		if !recovered {
			return resp, out, nil
		}
		trimmed, changed := applyMediaBounds(input, g.media.bounds(session, route))
		if !changed {
			return resp, out, nil
		}
		encoded, marshalErr := json.Marshal(input)
		if marshalErr != nil {
			return resp, out, nil
		}
		if bytes.Equal(encoded, raw) {
			return resp, out, nil
		}
		raw = encoded
		out.Trimmed += trimmed
		out.Retries++
	}
}
