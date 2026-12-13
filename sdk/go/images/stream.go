package images

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// readStream relays each draft immediately. Once a completed image arrives,
// return it even if a later event reports, for example, usage_unavailable.
func readStream(ctx context.Context, resp *http.Response, onPartial func(PartialImage)) (*Result, error) {
	out := &Result{}
	err := scanEvents(ctx, resp.Body, func(name string, data []byte) error {
		var event struct {
			problem
			metadata
			encodedImage
			Error     *problem `json:"error"`
			Index     int      `json:"partial_image_index"`
			CreatedAt int64    `json:"created_at"`
		}
		if json.Unmarshal(data, &event) != nil {
			return ErrInvalidResponse
		}
		if event.Error != nil {
			return event.Error.classify(resp)
		}
		// In a flat error, type may be the reason (usage_limit_reached)
		// while the SSE event name is the only indication of failure.
		if name == "error" || strings.HasSuffix(name, ".failed") {
			return event.problem.classify(resp)
		}
		if event.Type != "" {
			name = event.Type
		}
		switch {
		case name == "error" || strings.HasSuffix(name, ".failed"):
			return event.problem.classify(resp)
		case strings.HasSuffix(name, ".partial_image"):
			if event.Index < 0 || event.Index >= MaxPartialImages || out.PartialImages >= MaxPartialImages*maxImages {
				return ErrInvalidResponse
			}
			img, err := event.decode()
			if err != nil {
				return err
			}
			out.PartialImages++
			if onPartial != nil {
				onPartial(PartialImage{Index: event.Index, Data: img.Data, MediaType: img.MediaType})
			}
		case strings.HasSuffix(name, ".completed"):
			if len(out.Images) >= maxImages {
				return ErrInvalidResponse
			}
			img, err := event.decode()
			if err != nil {
				return err
			}
			out.Images = append(out.Images, img)
			return event.metadata.apply(out, event.CreatedAt)
		}
		return nil
	})
	if len(out.Images) == 0 {
		if err == nil {
			err = ErrInvalidResponse
		}
		return nil, err
	}
	out.StreamError = err
	return out, nil
}

const maxStreamBytes = 512 << 20

// scanEvents bounds the whole stream, each line and the joined SSE data lines.
func scanEvents(ctx context.Context, r io.Reader, handle func(string, []byte) error) error {
	stream := &io.LimitedReader{R: r, N: maxStreamBytes + 1}
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64<<10), maxResponseBytes+16)
	var name string
	var data []byte
	dispatch := func() error {
		// The proxy can still report an accounting error after an upstream
		// [DONE]. Read through to EOF to preserve this in Result.StreamError.
		if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			return nil
		}
		return handle(name, data)
	}
	for scanner.Scan() {
		if stream.N == 0 {
			return ErrResponseTooLarge
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			if err := dispatch(); err != nil {
				return err
			}
			name, data = "", data[:0]
		case bytes.HasPrefix(line, []byte("event:")):
			name = string(bytes.TrimSpace(line[len("event:"):]))
		case bytes.HasPrefix(line, []byte("data:")):
			part := bytes.TrimPrefix(line[len("data:"):], []byte(" "))
			if len(data) > 0 {
				data = append(data, '\n')
			}
			if len(data)+len(part) > maxResponseBytes {
				return ErrResponseTooLarge
			}
			data = append(data, part...)
		}
	}
	if stream.N == 0 || errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return ErrResponseTooLarge
	}
	if err := scanner.Err(); err != nil {
		return transportError(ctx, err)
	}
	return dispatch()
}
