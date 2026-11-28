//go:generate go-enum $GOFILE

package streaming

import (
	"fmt"
	"strings"
	"time"

	"github.com/domonda/go-errs"
	"github.com/ungerik/go-fs"
)

type RTSPTransport string //#enum

const (
	RTSPTransportTCP RTSPTransport = "tcp"
	RTSPTransportUDP RTSPTransport = "udp"
)

// Valid indicates if r is any of the valid values for RTSPTransport
func (r RTSPTransport) Valid() bool {
	switch r {
	case
		RTSPTransportTCP,
		RTSPTransportUDP:
		return true
	}
	return false
}

// Validate returns an error if r is none of the valid values for RTSPTransport
func (r RTSPTransport) Validate() error {
	if !r.Valid() {
		return fmt.Errorf("invalid value %#v for type streaming.RTSPTransport", r)
	}
	return nil
}

// String implements the fmt.Stringer interface for RTSPTransport
func (r RTSPTransport) String() string {
	return string(r)
}

type Stream struct {
	Name          string             `yaml:"name"`
	URL           string             `yaml:"url"`
	RTSPTransport RTSPTransport      `yaml:"rtsp_transport"`
	Scale         string             `yaml:"scale"`
	Watermarks    []*StreamWatermark `yaml:"watermarks"`
	// snapshot writes a jpg of the final (watermarked, scaled) video every 30s
	Snapshot bool `yaml:"snapshot"`
	// timelapse collects snapshot frames during the hours window and builds a daily film,
	// it implies the snapshot because frames are copied from it
	Timelapse *StreamTimelapse `yaml:"timelapse"`
}

// HasSnapshot is true when the ffmpeg command needs the snapshot output.
func (stream *Stream) HasSnapshot() bool {
	return stream.Snapshot || stream.Timelapse != nil
}

func (stream *Stream) Validate() error {
	if stream.Name == "" {
		return errs.New("missing stream name")
	}
	if stream.URL == "" {
		return errs.New("missing stream URL")
	}
	if err := stream.RTSPTransport.Validate(); err != nil {
		return err
	}
	for _, overlay := range stream.Watermarks {
		if err := overlay.Validate(); err != nil {
			return err
		}
	}
	if stream.Timelapse != nil {
		// parse once here so a bad window fails on server start and not later in the frame loop
		start, end, err := parseHours(stream.Timelapse.Hours)
		if err != nil {
			return err
		}
		stream.Timelapse.start, stream.Timelapse.end = start, end
	}
	return nil
}

// StreamTimelapse configures the daily timelapse of a stream.
type StreamTimelapse struct {
	// Hours is the daily capture window in Europe/Sarajevo time, formatted as "HH:MM-HH:MM".
	Hours string `yaml:"hours"`

	// window bounds as offsets from midnight, filled by Stream.Validate
	start, end time.Duration
}

// parseHours parses "HH:MM-HH:MM" into offsets from midnight, start must be before end.
func parseHours(hours string) (start, end time.Duration, err error) {
	from, to, ok := strings.Cut(hours, "-")
	if !ok {
		return 0, 0, errs.Errorf("invalid timelapse hours %q, expected HH:MM-HH:MM", hours)
	}
	for i, s := range []string{from, to} {
		t, err := time.Parse("15:04", s)
		if err != nil || len(s) != 5 {
			return 0, 0, errs.Errorf("invalid timelapse hours %q, expected HH:MM-HH:MM", hours)
		}
		offset := time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute
		if i == 0 {
			start = offset
		} else {
			end = offset
		}
	}
	if start >= end {
		return 0, 0, errs.Errorf("invalid timelapse hours %q, start must be before end", hours)
	}
	return start, end, nil
}

// sinceMidnight is the wall clock offset of t from midnight in t's location.
func sinceMidnight(t time.Time) time.Duration {
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second
}

// InWindow reports whether t (already in the timelapse location) is inside the hours window.
func (timelapse *StreamTimelapse) InWindow(t time.Time) bool {
	offset := sinceMidnight(t)
	return offset >= timelapse.start && offset < timelapse.end
}

// BeforeMiddle reports whether t (already in the timelapse location) is before the middle of the hours window,
// counting from midnight so the time before the window is included.
func (timelapse *StreamTimelapse) BeforeMiddle(t time.Time) bool {
	return sinceMidnight(t) < timelapse.start+(timelapse.end-timelapse.start)/2
}

// WindowOver reports whether the window of date (YYYY-MM-DD) has ended at now (already in the timelapse location).
func (timelapse *StreamTimelapse) WindowOver(date string, now time.Time) bool {
	today := now.Format(dateLayout)
	// iso dates compare fine as strings
	return date < today || (date == today && sinceMidnight(now) >= timelapse.end)
}

func (stream *Stream) UnmarshalYAML(unmarshal func(any) error) error {
	type WithDefaultsStream Stream // we create a new temp type to avoid infinite recursion
	withDefaultsStream := WithDefaultsStream{
		RTSPTransport: RTSPTransportTCP,
	}
	if err := unmarshal(&withDefaultsStream); err != nil {
		return err
	}
	*stream = Stream(withDefaultsStream)
	if err := stream.Validate(); err != nil {
		return err
	}
	return nil
}

type StreamWatermarkPosition string //#enum

const (
	StreamWatermarkPositionTopLeft     StreamWatermarkPosition = "top-left"
	StreamWatermarkPositionCenter      StreamWatermarkPosition = "center"
	StreamWatermarkPositionBottomRight StreamWatermarkPosition = "bottom-right"
)

// Valid indicates if s is any of the valid values for StreamWatermarkPosition
func (s StreamWatermarkPosition) Valid() bool {
	switch s {
	case
		StreamWatermarkPositionTopLeft,
		StreamWatermarkPositionCenter,
		StreamWatermarkPositionBottomRight:
		return true
	}
	return false
}

// Validate returns an error if s is none of the valid values for StreamWatermarkPosition
func (s StreamWatermarkPosition) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("invalid value %#v for type streaming.StreamWatermarkPosition", s)
	}
	return nil
}

// String implements the fmt.Stringer interface for StreamWatermarkPosition
func (s StreamWatermarkPosition) String() string {
	return string(s)
}

func (s StreamWatermarkPosition) FilterComplexWatermarkPosition() string {
	switch s {
	case StreamWatermarkPositionTopLeft:
		return "0:0"
	case StreamWatermarkPositionCenter:
		return "(main_w-overlay_w)/2:(main_h-overlay_h)/2"
	case StreamWatermarkPositionBottomRight:
		return "main_w-overlay_w:main_h-overlay_h"
	}
	panic(fmt.Sprintf("invalid stream overlay position %s", s))
}

type StreamWatermark struct {
	File     fs.File                 `yaml:"file"`
	Opacity  float32                 `yaml:"opacity"`
	Position StreamWatermarkPosition `yaml:"position"`
}

func (overlay *StreamWatermark) Validate() error {
	if overlay.File == "" {
		return errs.New("missing stream overlay file")
	}
	if overlay.Opacity == 0 {
		return errs.New("stream overlay opacity cannot be 0 ")
	}
	if overlay.Opacity < 0 {
		return errs.New("stream overlay opacity cannot be negative")
	}
	if overlay.Opacity > 1 {
		return errs.New("stream overlay opacity cannot be greater than 1")
	}
	if err := overlay.Position.Validate(); err != nil {
		return err
	}
	return nil
}
