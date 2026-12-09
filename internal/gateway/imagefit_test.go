package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"opencrabs2api/internal/config"
)

// noisyPNG returns a PNG data URI that, like a screenshot, is large enough to
// matter for the upstream character-based estimator.
func noisyPNG(t *testing.T, w, h int, seed int64) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(seed))
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.Intn(256))
	}
	img.Pix[3] = 255
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func testConfig(budget int) config.Config {
	c := config.Defaults()
	c.ImageMaxDimension = 400
	c.ImageJPEGQuality = 75
	c.ImageBudgetTokens = budget
	return c
}

func responsesRequest(uris ...string) map[string]any {
	content := make([]any, 0, len(uris)+1)
	content = append(content, map[string]any{"type": "input_text", "text": "look at these screenshots"})
	for _, uri := range uris {
		content = append(content, map[string]any{"type": "input_image", "image_url": uri})
	}
	return map[string]any{
		"model": "deepseek-v4.1-flash",
		"input": []any{map[string]any{"type": "message", "role": "user", "content": content}},
	}
}

func imageURIs(t *testing.T, input map[string]any) []string {
	t.Helper()
	var uris []string
	for _, slot := range collectImageSlots(input) {
		uris = append(uris, slot.dataURI())
	}
	return uris
}

func TestDefaultImageBudgetMatchesUpstreamCeiling(t *testing.T) {
	// The default must not give up headroom: a request the upstream accepts is
	// forwarded untouched, and fitting only starts at the ceiling itself.
	if got := config.Defaults().ImageBudgetTokens; got != upstreamInputCeilingTokens {
		t.Fatalf("default image budget is %d, want the upstream ceiling %d", got, upstreamInputCeilingTokens)
	}
}

func TestFitRequestImagesLeavesFittingRequestAlone(t *testing.T) {
	input := responsesRequest(noisyPNG(t, 40, 30, 1))
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitRequestImages(input, raw, testConfig(1000000))
	if fit.Changed || !bytes.Equal(fit.Body, raw) {
		t.Fatal("a request under budget must be forwarded unchanged")
	}
}

func TestFitRequestImagesShrinksInsteadOfDropping(t *testing.T) {
	uri := noisyPNG(t, 200, 150, 2)
	input := responsesRequest(uri)
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitRequestImages(input, raw, testConfig(40000))
	if !fit.Changed {
		t.Fatal("expected the request to be changed")
	}
	uris := imageURIs(t, input)
	if len(uris) != 1 {
		t.Fatalf("expected the image to be kept, got %d slots", len(uris))
	}
	if !strings.HasPrefix(uris[0], "data:image/jpeg;base64,") {
		t.Fatalf("expected a JPEG payload, got %.40q", uris[0])
	}
	if estimate := estimatedTokens(len(fit.Body)); estimate > 40000 {
		t.Fatalf("expected fit under budget, estimate %.0f", estimate)
	}
}

func TestFitRequestImagesDropsOldestWhenStillOver(t *testing.T) {
	uriA, uriB := noisyPNG(t, 200, 150, 3), noisyPNG(t, 200, 150, 4)
	// Calibrate the budget from the real encoded sizes, so the test does not
	// depend on how well JPEG happens to compress random pixels: the budget
	// must fit one re-encoded image but not two.
	shrunkA, ok := shrinkImageURI(uriA, 400, 75)
	if !ok {
		t.Fatal("expected the test image to be re-encoded")
	}
	shrunkB, ok := shrinkImageURI(uriB, 400, 75)
	if !ok {
		t.Fatal("expected the test image to be re-encoded")
	}
	budget := int(estimatedTokens(len(shrunkA)+len(shrunkB)+200) * 3 / 4)

	input := responsesRequest(uriA, uriB)
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitRequestImages(input, raw, testConfig(budget))
	if !fit.Changed {
		t.Fatal("expected the request to be changed")
	}
	slots := collectImageSlots(input)
	if len(slots) != 1 {
		t.Fatalf("expected one image to remain, got %d", len(slots))
	}
	if got := estimatedTokens(len(fit.Body)); got > float64(budget) {
		t.Fatalf("expected fit under budget %d, estimate %.0f", budget, got)
	}
	parts := input["input"].([]any)[0].(map[string]any)["content"].([]any)
	if first := parts[1].(map[string]any); first["type"] != "input_text" || first["text"] != imageElidedText {
		t.Fatalf("oldest image should be a placeholder, got %v", first)
	}
}

func TestFitRequestImagesKeepsImagesWhenTextAloneIsOverBudget(t *testing.T) {
	uri := noisyPNG(t, 100, 80, 5)
	input := responsesRequest(uri)
	input["input"].([]any)[0].(map[string]any)["content"] = append(
		input["input"].([]any)[0].(map[string]any)["content"].([]any),
		map[string]any{"type": "input_text", "text": strings.Repeat("x", 4000)},
	)
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	fit := fitRequestImages(input, raw, testConfig(800))
	if fit.Changed || !bytes.Equal(fit.Body, raw) {
		t.Fatal("images must not be dropped when the text alone already exceeds the budget")
	}
}

func TestShrinkImageURIClearsTransparencyToWhite(t *testing.T) {
	// Opaque noise on the top half keeps the PNG bigger than its JPEG, which
	// is what makes the re-encode happen at all: a uniformly transparent image
	// encodes smaller as PNG, and shrinkImageURI refuses to grow a payload.
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	rng := rand.New(rand.NewSource(6))
	for y := 0; y < 150; y++ {
		for x := 0; x < 400; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i+0] = uint8(rng.Intn(256))
			img.Pix[i+1] = uint8(rng.Intn(256))
			img.Pix[i+2] = uint8(rng.Intn(256))
			img.Pix[i+3] = 255
		}
	}
	for y := 150; y < 300; y++ {
		for x := 0; x < 400; x++ {
			img.Set(x, y, color.RGBA{0, 0, 0, 0})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	payload, ok := shrinkImageURI(uri, 100, 75)
	if !ok {
		t.Fatal("expected the image to be re-encoded")
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	out, err := jpeg.Decode(bytes.NewReader(decoded))
	if err != nil {
		t.Fatal(err)
	}
	// The result is 100x75; row 40 and below comes from fully transparent
	// source pixels, which must be composited onto white rather than black.
	r, g, b, _ := out.At(10, 40).RGBA()
	if r>>8 < 250 || g>>8 < 250 || b>>8 < 250 {
		t.Fatalf("transparent pixels should become white, got %d,%d,%d", r>>8, g>>8, b>>8)
	}
}
