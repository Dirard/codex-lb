// Adapted from the Codex Go Images API for codex-lb. See NOTICE and LICENSE-Codex.

package images

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// imageDimensions checks the header and looks for image data without
// decompressing an untrusted number of pixels.
func imageDimensions(data []byte, mediaType string) (int, int, bool) {
	switch mediaType {
	case "image/png":
		if !pngHasData(data) {
			return 0, 0, false
		}
	case "image/jpeg":
		if !bytes.Contains(data, []byte("\xff\xda")) || !bytes.Contains(data, []byte("\xff\xd9")) {
			return 0, 0, false
		}
	case "image/gif":
		if !bytes.Contains(data, []byte("\x00\x3b")) || !bytes.Contains(data, []byte("\x2c")) {
			return 0, 0, false
		}
	case "image/webp":
		return webpDimensions(data)
	default:
		return 0, 0, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	return cfg.Width, cfg.Height, err == nil && cfg.Width > 0 && cfg.Height > 0
}

// DecodeConfig can succeed on just a PNG signature and IHDR. Require a
// non-empty IDAT and the final IEND at actual chunk boundaries.
func pngHasData(data []byte) bool {
	havePixels := false
	for pos := int64(8); pos+12 <= int64(len(data)); {
		n := int64(binary.BigEndian.Uint32(data[pos:]))
		end := pos + 8 + n
		if end+4 > int64(len(data)) || crc32.ChecksumIEEE(data[pos+4:end]) != binary.BigEndian.Uint32(data[end:end+4]) {
			return false
		}
		switch string(data[pos+4 : pos+8]) {
		case "IDAT":
			havePixels = havePixels || n > 0
		case "IEND":
			return havePixels && n == 0
		}
		pos += n + 12
	}
	return false
}

// webpDimensions checks the RIFF envelope and reads the first WebP header.
// Extended WebP stores the canvas size before the image or animation chunks.
func webpDimensions(data []byte) (int, int, bool) {
	if len(data) < 20 {
		return 0, 0, false
	}
	size := int64(binary.LittleEndian.Uint32(data[4:8])) + 8
	end := int64(binary.LittleEndian.Uint32(data[16:20])) + 20
	if size > int64(len(data)) || end > size {
		return 0, 0, false
	}
	header := data[20:end]
	kind := string(data[12:16])
	if kind == "VP8X" {
		if len(header) != 10 || !webpHasFrame(data[end:size], true) {
			return 0, 0, false
		}
		w := binary.LittleEndian.Uint32(header[3:7]) >> 8
		h := binary.LittleEndian.Uint32(header[6:10]) >> 8
		return 1 + int(w), 1 + int(h), true
	}
	return webpFrameDimensions(kind, header)
}

// Extended WebP can have metadata before the first image. An animated
// frame contains a 16-byte header followed by its own image chunks.
func webpHasFrame(data []byte, allowAnimation bool) bool {
	for len(data) >= 8 {
		kind := string(data[:4])
		n := int64(binary.LittleEndian.Uint32(data[4:8]))
		next := 8 + n + n%2
		if next > int64(len(data)) {
			return false
		}
		chunk := data[8 : 8+n]
		switch kind {
		case "VP8 ", "VP8L":
			_, _, ok := webpFrameDimensions(kind, chunk)
			return ok
		case "ANMF":
			return allowAnimation && len(chunk) > 16 && webpHasFrame(chunk[16:], false)
		}
		data = data[next:]
	}
	return false
}

func webpFrameDimensions(kind string, header []byte) (int, int, bool) {
	switch kind {
	case "VP8 ":
		if len(header) > 10 && string(header[3:6]) == "\x9d\x01\x2a" {
			w := binary.LittleEndian.Uint16(header[6:8]) & 0x3fff
			h := binary.LittleEndian.Uint16(header[8:10]) & 0x3fff
			return int(w), int(h), w > 0 && h > 0
		}
	case "VP8L":
		if len(header) > 5 && header[0] == 0x2f {
			bits := binary.LittleEndian.Uint32(header[1:5])
			return 1 + int(bits&0x3fff), 1 + int((bits>>14)&0x3fff), true
		}
	}
	return 0, 0, false
}

// InputImage is one encoded file or server-side reference.
type InputImage struct {
	data   []byte
	url    string
	fileID string
}

// ImageBytes uses a PNG, JPEG, GIF or WebP file. The bytes are borrowed until Edit returns.
func ImageBytes(data []byte) InputImage { return InputImage{data: data} }

// ImageURL passes an HTTPS or data URL to the server. The SDK never fetches it.
func ImageURL(value string) InputImage { return InputImage{url: value} }

// ImageFileID references a file belonging to this key on the server.
func ImageFileID(id string) InputImage { return InputImage{fileID: id} }

// MarshalJSON encodes this input as a single image_url or file_id.
func (in InputImage) MarshalJSON() ([]byte, error) {
	ref := struct {
		URL    string `json:"image_url,omitempty"`
		FileID string `json:"file_id,omitempty"`
	}{in.url, in.fileID}
	if len(in.data) != 0 {
		ref.URL = "data:" + http.DetectContentType(in.data) + ";base64," + base64.StdEncoding.EncodeToString(in.data)
	}
	return json.Marshal(ref)
}

func (in InputImage) valid() bool {
	switch {
	case len(in.data) > 0:
		switch http.DetectContentType(in.data) {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
			return true
		}
	case in.url != "":
		if strings.HasPrefix(in.url, "data:image/") {
			_, encoded, ok := strings.Cut(in.url, ";base64,")
			return ok && encoded != ""
		}
		u, err := url.Parse(in.url)
		return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
	case strings.TrimSpace(in.fileID) != "":
		return true
	}
	return false
}

// bytes gives access to inline files for mask checks without downloading any reference.
func (in InputImage) bytes() []byte {
	if strings.HasPrefix(in.url, "data:") {
		_, encoded, _ := strings.Cut(in.url, ";base64,")
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err == nil {
			return data
		}
	}
	return in.data
}

func validateInputs(inputs []InputImage, mask *InputImage, maxRequestBytes int) error {
	// Check the aggregate size before allocating any base64 strings.
	if mask != nil {
		inputs = append(slices.Clone(inputs), *mask)
	}
	remaining := maxRequestBytes
	for _, in := range inputs {
		if len(in.data) > 3*(remaining/4) || len(in.url) > remaining || len(in.fileID) > remaining {
			return errors.New("images: inputs exceed request size limit")
		}
		remaining -= base64.StdEncoding.EncodedLen(len(in.data)) + len(in.url) + len(in.fileID)
		if !in.valid() {
			return errors.New("images: expected image bytes, HTTPS or data URL, or file ID")
		}
	}
	if mask == nil {
		return nil
	}
	// Check dimensions and alpha when the standard library knows the format.
	data := mask.bytes()
	m, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	if format == "jpeg" || format == "png" && m.ColorModel != color.NRGBAModel &&
		m.ColorModel != color.NRGBA64Model && !bytes.Contains(data, []byte("tRNS")) {
		return errors.New("images: mask requires an alpha channel")
	}
	base, _, err := image.DecodeConfig(bytes.NewReader(inputs[0].bytes()))
	if err == nil && (m.Width != base.Width || m.Height != base.Height) {
		return errors.New("images: mask dimensions must match the base image")
	}
	return nil
}
