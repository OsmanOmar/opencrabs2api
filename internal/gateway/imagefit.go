package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"strings"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/jsonutil"
)

// The upstream pre-flight estimator counts every character of the request
// body, base64 image payloads included, as text at about 3.5 characters per
// token and rejects anything at or above 400000 estimated tokens. A long
// computer-use thread therefore 413s even when the model's real token usage is
// far below its context window. fitRequestImages re-encodes inline images and,
// when that is still not enough, replaces the oldest ones with a short text
// notice so the request can be sent at all.
const (
	estimatedCharsPerToken = 3.5
	// upstreamInputCeilingTokens is where the upstream rejects a request, and it
	// is also the default fitting budget: nothing below the ceiling is trimmed.
	upstreamInputCeilingTokens = 400000
	imageElidedText            = "[image omitted by the local gateway: the request exceeded the upstream input limit; re-take the screenshot if it is still needed]"
)

const (
	imageResponses = iota + 1
	imageChat
	imageAnthropic
)

type imageSlot struct {
	part map[string]any
	kind int
}

// collectImageSlots finds every inline image part, in document order, which
// for a conversation means oldest first. Remote image URLs are left alone
// because the estimator never sees their bytes.
func collectImageSlots(node any) []imageSlot {
	var slots []imageSlot
	var walk func(any)
	walk = func(v any) {
		switch n := v.(type) {
		case map[string]any:
			if kind := imageSlotKind(n); kind != 0 {
				slots = append(slots, imageSlot{part: n, kind: kind})
				return
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(node)
	return slots
}

func imageSlotKind(part map[string]any) int {
	switch jsonutil.StringAt(part, "type") {
	case "input_image":
		if uri, ok := part["image_url"].(string); ok && strings.HasPrefix(uri, "data:image/") {
			return imageResponses
		}
	case "image_url":
		if obj, ok := part["image_url"].(map[string]any); ok && strings.HasPrefix(jsonutil.StringAt(obj, "url"), "data:image/") {
			return imageChat
		}
	case "image":
		src, ok := part["source"].(map[string]any)
		if ok && jsonutil.StringAt(src, "type") == "base64" && jsonutil.StringAt(src, "data") != "" && strings.HasPrefix(jsonutil.StringAt(src, "media_type"), "image/") {
			return imageAnthropic
		}
	}
	return 0
}

func (s imageSlot) dataURI() string {
	switch s.kind {
	case imageResponses:
		uri, _ := s.part["image_url"].(string)
		return uri
	case imageChat:
		obj, _ := s.part["image_url"].(map[string]any)
		return jsonutil.StringAt(obj, "url")
	case imageAnthropic:
		src, _ := s.part["source"].(map[string]any)
		return "data:" + jsonutil.StringAt(src, "media_type") + ";base64," + jsonutil.StringAt(src, "data")
	}
	return ""
}

func (s imageSlot) setJPEG(payload string) {
	switch s.kind {
	case imageResponses:
		s.part["image_url"] = "data:image/jpeg;base64," + payload
	case imageChat:
		obj, _ := s.part["image_url"].(map[string]any)
		obj["url"] = "data:image/jpeg;base64," + payload
	case imageAnthropic:
		src, _ := s.part["source"].(map[string]any)
		src["media_type"] = "image/jpeg"
		src["data"] = payload
	}
}

// elide turns the image part into the text part the surrounding protocol
// expects, keeping the position so the turn structure stays valid.
func (s imageSlot) elide() {
	for key := range s.part {
		delete(s.part, key)
	}
	if s.kind == imageResponses {
		s.part["type"] = "input_text"
	} else {
		s.part["type"] = "text"
	}
	s.part["text"] = imageElidedText
}

// imageFit reports what fitRequestImages did to a request body so the gateway
// can surface it in a response header.
type imageFit struct {
	Body    []byte
	Before  int
	After   int
	Images  int
	Elided  int
	Changed bool
}

// encodeStep is one rung of the quality ladder an over-budget request walks.
type encodeStep struct {
	dim, quality int
}

// imageSteps starts at the configured quality and gets progressively harsher,
// so a thread that is only slightly over the ceiling keeps full-size images
// and a thread that is far over still fits instead of being rejected. A
// non-positive max dimension disables downscaling, leaving quality as the only
// lever.
func imageSteps(c config.Config) []encodeStep {
	steps := []encodeStep{{c.ImageMaxDimension, c.ImageJPEGQuality}}
	if c.ImageMaxDimension <= 0 {
		for _, q := range []int{60, 48} {
			if q < steps[len(steps)-1].quality {
				steps = append(steps, encodeStep{0, q})
			}
		}
		return steps
	}
	for _, s := range []encodeStep{{896, 72}, {768, 68}, {640, 60}, {512, 48}} {
		if s.dim < steps[len(steps)-1].dim {
			steps = append(steps, s)
		}
	}
	return steps
}

// fitRequestImages leaves a request that already fits untouched. Otherwise it
// walks imageSteps, re-encoding every inline image from its original payload
// at each rung (the two newest images lag one rung so the screenshot the model
// is acting on stays legible), and only when even the smallest rung does not
// fit does it drop the oldest images. The upstream rejects at or above the
// ceiling, so fitting targets strictly below it. An image is never dropped when
// the request would reach the budget without any image at all, because that
// only loses context without avoiding the upstream error.
func fitRequestImages(input map[string]any, raw []byte, c config.Config) imageFit {
	res := imageFit{Body: raw, Before: len(raw), After: len(raw)}
	budget := float64(c.ImageBudgetTokens)
	if c.ImageBudgetTokens <= 0 || estimatedTokens(len(raw)) < budget {
		return res
	}
	slots := collectImageSlots(input)
	res.Images = len(slots)
	if len(slots) == 0 {
		return res
	}
	originals := make([]string, len(slots))
	imageChars := 0
	for i, slot := range slots {
		originals[i] = slot.dataURI()
		imageChars += len(originals[i])
	}
	if imageChars == 0 || estimatedTokens(len(raw)-imageChars) >= budget {
		return res
	}
	failed := func() imageFit {
		return imageFit{Body: raw, Before: len(raw), After: len(raw), Images: res.Images}
	}
	steps := imageSteps(c)
	for k, step := range steps {
		for i, slot := range slots {
			use := step
			if k > 0 && i >= len(slots)-2 {
				use = steps[k-1]
			}
			payload, ok := shrinkImageURI(originals[i], use.dim, use.quality)
			if !ok {
				continue
			}
			slot.setJPEG(payload)
			res.Changed = true
		}
		marshaled, err := json.Marshal(input)
		if err != nil {
			return failed()
		}
		res.Body, res.After = marshaled, len(marshaled)
		if estimatedTokens(len(marshaled)) < budget {
			return res
		}
	}
	for _, slot := range slots[:len(slots)-1] {
		if estimatedTokens(len(res.Body)) < budget {
			break
		}
		slot.elide()
		res.Changed = true
		res.Elided++
		marshaled, err := json.Marshal(input)
		if err != nil {
			return failed()
		}
		res.Body, res.After = marshaled, len(marshaled)
	}
	return res
}

func estimatedTokens(chars int) float64 {
	if chars <= 0 {
		return 0
	}
	return float64(chars) / estimatedCharsPerToken
}

// shrinkImageURI re-encodes a data URI image as JPEG, downscaling it so its
// longest edge is at most maxDim (0 keeps the original dimensions). It reports
// false when the payload is not a decodable image or when the result would not
// be smaller than the original, in which case the original stays as it is.
func shrinkImageURI(uri string, maxDim, quality int) (string, bool) {
	header, data, ok := strings.Cut(strings.TrimPrefix(uri, "data:"), ",")
	if !ok {
		return "", false
	}
	media, isBase64 := strings.CutSuffix(header, ";base64")
	if !isBase64 || !strings.HasPrefix(media, "image/") {
		return "", false
	}
	decoded, err := decodeBase64(data)
	if err != nil {
		return "", false
	}
	src, _, err := image.Decode(bytes.NewReader(decoded))
	if err != nil {
		return "", false
	}
	dst := resizeToFit(src, maxDim)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return "", false
	}
	if buf.Len() >= len(decoded) {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), true
}

func decodeBase64(s string) ([]byte, error) {
	if decoded, err := base64.StdEncoding.DecodeString(s); err == nil {
		return decoded, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func resizeToFit(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if maxDim <= 0 || (w <= maxDim && h <= maxDim) {
		return src
	}
	tw, th := maxDim, maxDim
	if w >= h {
		th = int(math.Round(float64(h) * float64(maxDim) / float64(w)))
	} else {
		tw = int(math.Round(float64(w) * float64(maxDim) / float64(h)))
	}
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	return boxResize(src, tw, th)
}

// boxResize averages each destination pixel over the source rectangle it
// covers and composites transparency onto white, so a transparent screenshot
// does not turn black when it is re-encoded as JPEG.
func boxResize(src image.Image, tw, th int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		ys := b.Min.Y + y*sh/th
		ye := b.Min.Y + (y+1)*sh/th
		if ye <= ys {
			ye = ys + 1
		}
		for x := 0; x < tw; x++ {
			xs := b.Min.X + x*sw/tw
			xe := b.Min.X + (x+1)*sw/tw
			if xe <= xs {
				xe = xs + 1
			}
			var r, g, bl, n uint64
			for sy := ys; sy < ye; sy++ {
				for sx := xs; sx < xe; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					// Premultiplied source over an opaque white background.
					inv := uint64(0xffff - ca)
					r += uint64(cr) + inv
					g += uint64(cg) + inv
					bl += uint64(cb) + inv
					n++
				}
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i+0] = uint8(r / n >> 8)
			dst.Pix[i+1] = uint8(g / n >> 8)
			dst.Pix[i+2] = uint8(bl / n >> 8)
			dst.Pix[i+3] = 0xff
		}
	}
	return dst
}
