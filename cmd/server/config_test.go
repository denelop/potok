package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeConfig writes content to a potok.yml in a temp dir that is also the working dir,
// so both the POTOK_CONFIG path and the ./potok.yml fallback can be exercised
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "potok.yml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfig(t *testing.T) {
	// the fallback to ./potok.yml when POTOK_CONFIG is unset, defaults fill everything not in the file
	t.Setenv("POTOK_CONFIG", "")
	writeConfig(t, "streaming:\n  dir: /tmp/streams\nstreams:\n  - name: My Camera\n    url: rtsp://camera.example.com/stream\n")
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	if config.Server.Port != 53030 || config.Timelapse.KeepFrames != 48*time.Hour || config.Timelapse.KeepVideos != 9600*time.Hour ||
		config.Timelapse.MaxSizeGB != 50 || config.Timelapse.MinFreeGB != 10 || config.DVR.Dir != "" || config.DVR.MaxSizeGB != 25 {
		t.Errorf("defaults not applied: %+v %+v %+v", config.Server, config.Timelapse, config.DVR)
	}
	if len(config.Streams) != 1 || config.Streams[0].RTSPTransport != "tcp" {
		t.Errorf("streams: %+v", config.Streams)
	}

	// POTOK_CONFIG wins over ./potok.yml
	path := writeConfig(t, "streaming:\n  dir: /tmp/streams\ntimelapse:\n  keep_frames: 1h\n  max_size: 80\n")
	t.Chdir(t.TempDir())
	t.Setenv("POTOK_CONFIG", path)
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	if config.Timelapse.KeepFrames != time.Hour || config.Timelapse.MaxSizeGB != 80 {
		t.Errorf("values from file not applied: %+v", config.Timelapse)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	for content, want := range map[string]string{
		"streaming:\n  dir: /tmp/streams\n  dri: /tmp/typo\n": "field dri not found",
		"streaming:\n  delete_contents_on_start: true\n":      "streaming.dir is required",
		"streaming:\n  dir: /tmp/streams\nstreams:\n  - name: My Camera\n    url: rtsp://camera.example.com/stream\n    timelapse:\n      hours: \"07:00-22:00\"\n": "timelapse.dir is required",
		"streaming:\n  dir: /tmp/streams\ndvr:\n  dir: /tmp/dvr\n  max_size: 0\n":                                                                                   "dvr.max_size must be positive",
		// stream validation still runs inside the file
		"streaming:\n  dir: /tmp/streams\nstreams:\n  - name: My Camera\n": "missing stream URL",
	} {
		t.Setenv("POTOK_CONFIG", writeConfig(t, content))
		if err := loadConfig(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want error containing %q, got %v", want, err)
		}
	}

	// no file at all
	t.Setenv("POTOK_CONFIG", "")
	t.Chdir(t.TempDir())
	if err := loadConfig(); err == nil {
		t.Error("expected error without a config file")
	}
}
