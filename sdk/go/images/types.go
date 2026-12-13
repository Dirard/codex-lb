// Adapted from the Codex Go Images API for codex-lb. See NOTICE and LICENSE-Codex.

// Package images creates and edits images through the dedicated codex-lb HTTP routes.
// Use NewClient, then Generate or Edit for full control, or Draw for a single drawing.
package images

import "time"

const (
	DefaultModel     = "gpt-image-2"
	SizeAuto         = "auto"
	MaxPartialImages = 3
)

type Quality string
type Background string
type OutputFormat string
type Moderation string
type InputFidelity string

const (
	QualityAuto   Quality = "auto"
	QualityLow    Quality = "low"
	QualityMedium Quality = "medium"
	QualityHigh   Quality = "high"

	BackgroundAuto        Background = "auto"
	BackgroundOpaque      Background = "opaque"
	BackgroundTransparent Background = "transparent"

	OutputFormatPNG  OutputFormat = "png"
	OutputFormatJPEG OutputFormat = "jpeg"
	OutputFormatWebP OutputFormat = "webp"

	ModerationAuto Moderation = "auto"
	ModerationLow  Moderation = "low"

	InputFidelityLow  InputFidelity = "low"
	InputFidelityHigh InputFidelity = "high"
)

// Options apply to both Generate and Edit. The server chooses unspecified
// settings except Model, which defaults to DefaultModel.
type Options struct {
	Model             string       `json:"model"`
	Size              string       `json:"size,omitempty"`
	Quality           Quality      `json:"quality,omitempty"`
	Background        Background   `json:"background,omitempty"`
	N                 int          `json:"n,omitempty"`
	OutputFormat      OutputFormat `json:"output_format,omitempty"`
	OutputCompression *int         `json:"output_compression,omitempty"`
	Moderation        Moderation   `json:"moderation,omitempty"`

	// PartialImages (1–3) implies Stream. A callback alone requests three drafts.
	// Callbacks run synchronously in arrival order, possibly zero times.
	Stream         bool               `json:"stream,omitempty"`
	PartialImages  int                `json:"partial_images,omitempty"`
	OnPartialImage func(PartialImage) `json:"-"`
}

type GenerateRequest struct {
	Prompt string
	Options
}

// EditRequest uses Images[0] as the base and up to 15 more images as ordered
// references. A mask applies to the base only.
type EditRequest struct {
	Prompt        string
	Images        []InputImage
	Mask          *InputImage
	InputFidelity InputFidelity
	Options
}

// DrawRequest accepts encoded image files in memory, base first. Draw asks
// for medium quality by default. OnFrame receives one-based draft numbers.
type DrawRequest struct {
	Prompt      string
	Images      [][]byte
	Mask        []byte
	Model       string
	Size        string
	Quality     Quality
	Transparent bool
	OnFrame     func(number int, data []byte)
}

// PartialImage is a draft with the server's zero-based index.
type PartialImage struct {
	Index     int
	Data      []byte
	MediaType string
}

// Image holds the decoded file and its metadata. Dimensions are zero if unknown.
type Image struct {
	Data          []byte
	MediaType     string
	Width, Height int
	GenerationID  string
	RevisedPrompt string
}

// Usage reports tokens for the whole request. Unreported counts are zero.
type Usage struct {
	InputTokens, InputTextTokens, InputImageTokens    int64
	OutputTokens, OutputTextTokens, OutputImageTokens int64
	TotalTokens                                       int64
}

// Result includes the settings the server actually reported.
type Result struct {
	Images            []Image
	Created           time.Time
	Size              string
	Quality           Quality
	Background        Background
	OutputFormat      OutputFormat
	Usage             Usage
	RequestID         string
	ImagegenRequestID string
	PartialImages     int

	// StreamError records a failure after at least one completed image.
	// Keep the delivered images. The request may already have been charged.
	StreamError error
}

// Image returns the first completed image, or a zero value for an empty result.
func (r *Result) Image() Image {
	if r == nil || len(r.Images) == 0 {
		return Image{}
	}
	return r.Images[0]
}
