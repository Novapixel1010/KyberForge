// Package probe wraps ffprobe.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Stream is a subset of ffprobe stream data.
type Stream struct {
	Index     int    `json:"index"`
	CodecType string `json:"codec_type"`
	CodecName string `json:"codec_name"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	PixFmt    string `json:"pix_fmt,omitempty"`
	Channels  int    `json:"channels,omitempty"`
	Language  string `json:"language,omitempty"`
}

// Info is the parsed result of probing a media file.
type Info struct {
	Format   string   `json:"format"`
	Duration float64  `json:"duration"`
	BitRate  int64    `json:"bit_rate"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Codec    string   `json:"codec"`
	PixFmt   string   `json:"pix_fmt"`
	Streams  []Stream `json:"streams"`
}

// HasVideo reports whether a real video stream was found.
func (i *Info) HasVideo() bool { return i != nil && i.Width > 0 && i.Height > 0 }

type rawOutput struct {
	Streams []struct {
		Index       int               `json:"index"`
		CodecType   string            `json:"codec_type"`
		CodecName   string            `json:"codec_name"`
		Width       int               `json:"width"`
		Height      int               `json:"height"`
		PixFmt      string            `json:"pix_fmt"`
		Channels    int               `json:"channels"`
		Tags        map[string]string `json:"tags"`
		Disposition map[string]int    `json:"disposition"`
	} `json:"streams"`
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
		BitRate    string `json:"bit_rate"`
	} `json:"format"`
}

// Binary is the ffprobe executable name or path.
var Binary = "ffprobe"

// File runs ffprobe on path. Errors include ffprobe's stderr.
func File(ctx context.Context, path string) (*Info, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, Binary, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		return nil, nil, fmt.Errorf("ffprobe failed: %s", msg)
	}
	info, err := Parse(stdout.Bytes())
	return info, stdout.Bytes(), err
}

// Parse decodes ffprobe JSON output.
func Parse(b []byte) (*Info, error) {
	var raw rawOutput
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("decode ffprobe output: %w", err)
	}
	info := &Info{Format: raw.Format.FormatName}
	info.Duration, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	info.BitRate, _ = strconv.ParseInt(raw.Format.BitRate, 10, 64)
	for _, s := range raw.Streams {
		st := Stream{Index: s.Index, CodecType: s.CodecType, CodecName: s.CodecName, Width: s.Width, Height: s.Height, PixFmt: s.PixFmt, Channels: s.Channels, Language: s.Tags["language"]}
		info.Streams = append(info.Streams, st)
		// Cover art is exposed as a video stream; skip attached pictures.
		if s.CodecType == "video" && s.Disposition["attached_pic"] == 0 && info.Width == 0 {
			info.Width, info.Height, info.Codec, info.PixFmt = s.Width, s.Height, s.CodecName, s.PixFmt
		}
	}
	return info, nil
}
