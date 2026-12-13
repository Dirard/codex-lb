package images

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"
)

// codex-lb bounds an ordinary JSON result or a single SSE payload at 32 MiB.
const maxResponseBytes = 32 << 20

type encodedImage struct {
	B64           string `json:"b64_json"`
	GenerationID  string `json:"generation_id"`
	RevisedPrompt string `json:"revised_prompt"`
}

func (in encodedImage) decode() (Image, error) {
	data, err := base64.StdEncoding.DecodeString(in.B64)
	if err != nil || len(data) == 0 {
		return Image{}, ErrInvalidResponse
	}
	mediaType := http.DetectContentType(data)
	width, height, ok := imageDimensions(data, mediaType)
	if !ok {
		return Image{}, ErrInvalidResponse
	}
	return Image{
		Data: data, MediaType: mediaType, Width: width, Height: height,
		GenerationID: in.GenerationID, RevisedPrompt: in.RevisedPrompt,
	}, nil
}

// tokenCount distinguishes missing counters from an explicit zero and rejects
// null, negative or out-of-range values before reconciling aliases.
type tokenCount struct {
	value int64
	set   bool
}

func (c *tokenCount) UnmarshalJSON(raw []byte) error {
	n, err := strconv.ParseUint(string(raw), 10, 63)
	if err != nil {
		return ErrInvalidResponse
	}
	c.value, c.set = int64(n), true
	return nil
}

func (c tokenCount) agree(other tokenCount) (int64, bool) {
	if !c.set {
		return other.value, true
	}
	return c.value, !other.set || c.value == other.value
}

type tokenDetails struct {
	Text  tokenCount `json:"text_tokens"`
	Image tokenCount `json:"image_tokens"`
}

type usageReport struct {
	Input             tokenCount   `json:"input_tokens"`
	Prompt            tokenCount   `json:"prompt_tokens"`
	Output            tokenCount   `json:"output_tokens"`
	Completion        tokenCount   `json:"completion_tokens"`
	Total             tokenCount   `json:"total_tokens"`
	InputDetails      tokenDetails `json:"input_tokens_details"`
	PromptDetails     tokenDetails `json:"prompt_tokens_details"`
	OutputDetails     tokenDetails `json:"output_tokens_details"`
	CompletionDetails tokenDetails `json:"completion_tokens_details"`
}

// usage reconciles the two names for each counter. The server reports usage
// for the entire request, even when it sends more than one completed image.
func (u usageReport) usage() (Usage, error) {
	input, inputOK := u.Input.agree(u.Prompt)
	output, outputOK := u.Output.agree(u.Completion)
	if !inputOK || !outputOK || !u.Input.set && !u.Prompt.set || !u.Output.set && !u.Completion.set ||
		input > math.MaxInt64-output || u.Total.set && u.Total.value != input+output {
		return Usage{}, ErrInvalidResponse
	}
	inputText, itOK := u.InputDetails.Text.agree(u.PromptDetails.Text)
	inputImage, iiOK := u.InputDetails.Image.agree(u.PromptDetails.Image)
	outputText, otOK := u.OutputDetails.Text.agree(u.CompletionDetails.Text)
	outputImage, oiOK := u.OutputDetails.Image.agree(u.CompletionDetails.Image)
	if !itOK || !iiOK || !otOK || !oiOK {
		return Usage{}, ErrInvalidResponse
	}
	return Usage{
		InputTokens: input, InputTextTokens: inputText, InputImageTokens: inputImage,
		OutputTokens: output, OutputTextTokens: outputText, OutputImageTokens: outputImage,
		TotalTokens: input + output,
	}, nil
}

type metadata struct {
	Size         string          `json:"size"`
	Quality      Quality         `json:"quality"`
	Background   Background      `json:"background"`
	OutputFormat OutputFormat    `json:"output_format"`
	Usage        json.RawMessage `json:"usage"`
}

func (m metadata) apply(r *Result, created int64) error {
	r.Size, r.Quality, r.Background, r.OutputFormat = m.Size, m.Quality, m.Background, m.OutputFormat
	if created > 0 {
		r.Created = time.Unix(created, 0).UTC()
	}
	if len(m.Usage) == 0 {
		return nil
	}
	var report *usageReport
	if json.Unmarshal(m.Usage, &report) != nil {
		return ErrInvalidResponse
	}
	if report != nil {
		usage, err := report.usage()
		if err != nil {
			return err
		}
		r.Usage = usage
	}
	return nil
}

// readJSON decodes completed images, revised prompts and usage. A fixed array
// with one overflow slot bounds allocations for a malformed long list of images.
func readJSON(ctx context.Context, resp *http.Response) (*Result, error) {
	if resp.ContentLength > maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, transportError(ctx, err)
	}
	if len(data) > maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	var reply struct {
		metadata
		Created int64                          `json:"created"`
		Data    [maxImages + 1]json.RawMessage `json:"data"`
		Error   *problem                       `json:"error"`
	}
	if json.Unmarshal(data, &reply) != nil {
		return nil, ErrInvalidResponse
	}
	if reply.Error != nil {
		return nil, reply.Error.classify(resp)
	}
	if reply.Data[0] == nil || reply.Data[maxImages] != nil {
		return nil, ErrInvalidResponse
	}
	result := &Result{}
	if err := reply.metadata.apply(result, reply.Created); err != nil {
		return nil, err
	}
	for _, raw := range reply.Data {
		if raw == nil {
			break
		}
		var payload encodedImage
		if json.Unmarshal(raw, &payload) != nil {
			return nil, ErrInvalidResponse
		}
		img, err := payload.decode()
		if err != nil {
			return nil, err
		}
		result.Images = append(result.Images, img)
	}
	return result, nil
}
