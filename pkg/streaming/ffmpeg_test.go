package streaming

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/ungerik/go-fs"
)

// skipWithoutFFmpeg skips tests that run the real ffmpeg/ffprobe binaries when they aren't installed.
func skipWithoutFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
}

// runFFmpeg runs ffmpeg with args and fails the test with its output on error.
func runFFmpeg(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.Command("ffmpeg", append([]string{"-y", "-nostats", "-loglevel", "error"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

func TestBuildTimelapseFilms(t *testing.T) {
	skipWithoutFFmpeg(t)

	config.Timelapse.Dir = fs.File(t.TempDir())
	t.Cleanup(func() { config.Timelapse.Dir = "" })

	// spaces, a quote and glob chars, all of which must survive the ffconcat list
	stream := &Stream{Name: "My 'Camera' [*?]", Timelapse: &StreamTimelapse{}}
	stream.Timelapse.start, stream.Timelapse.end, _ = parseHours("07:00-22:00")

	// a full day with 30 frames and a day with one frame short of a second of film
	for date, count := range map[string]string{"2025-01-14": "30", "2025-01-15": "24"} {
		dayDir := config.Timelapse.Dir.Join("frames", stream.Name, date)
		if err := dayDir.MakeAllDirs(); err != nil {
			t.Fatal(err)
		}
		// frames named like the frame copier does, 07-00-00.jpg, 07-01-00.jpg, ...
		runFFmpeg(t, "-f", "lavfi", "-i", "testsrc=size=640x360:rate=1", "-frames:v", count, "-q:v", "2", dayDir.AbsPath()+"/07-%02d-00.jpg")
	}

	buildTimelapseFilms(context.Background(), []*Stream{stream})

	videosDir := config.Timelapse.Dir.Join("videos", stream.Name)
	if videosDir.Join("2025-01-15.mp4").Exists() {
		t.Error("day with fewer than 25 frames got a film")
	}
	film := videosDir.Join("2025-01-14.mp4")
	if !film.Exists() {
		t.Fatal("film not built")
	}
	// no leftovers from the build
	for _, name := range []string{"2025-01-14.mp4.tmp", "2025-01-14.ffconcat.tmp"} {
		if videosDir.Join(name).Exists() {
			t.Errorf("leftover %s", name)
		}
	}

	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,r_frame_rate,nb_frames",
		"-of", "default=noprint_wrappers=1", film.AbsPath()).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v\n%s", err, out)
	}
	for _, want := range []string{"codec_name=h264", "width=1920", "r_frame_rate=25/1", "nb_frames=30"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("ffprobe output missing %s:\n%s", want, out)
		}
	}

	// faststart puts the moov atom before mdat so players can start before the whole file loaded
	data, err := film.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if moov, mdat := bytes.Index(data, []byte("moov")), bytes.Index(data, []byte("mdat")); moov < 0 || mdat < 0 || moov > mdat {
		t.Errorf("expected moov before mdat, got moov at %d and mdat at %d", moov, mdat)
	}
}

func TestStreamArgs(t *testing.T) {
	skipWithoutFFmpeg(t)

	watermark := fs.File(t.TempDir()).Join("watermark.png")
	runFFmpeg(t, "-f", "lavfi", "-i", "color=c=red@0.5:s=64x64,format=rgba", "-frames:v", "1", watermark.AbsPath())

	for name, stream := range map[string]*Stream{
		"plain":    {Name: "My Camera"},
		"snapshot": {Name: "My Camera", Snapshot: true},
		"watermark and scale": {
			Name:     "My Camera",
			Snapshot: true,
			Scale:    "320:-2",
			Watermarks: []*StreamWatermark{
				{File: watermark, Opacity: 0.5, Position: StreamWatermarkPositionTopLeft},
				{File: watermark, Opacity: 1, Position: StreamWatermarkPositionBottomRight},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			streamDir := fs.File(t.TempDir()).Join(stream.Name)
			if err := streamDir.MakeAllDirs(); err != nil {
				t.Fatal(err)
			}
			// a few seconds of generated video with audio stands in for the camera,
			// as a single input because watermark inputs are numbered from 1
			args, err := streamArgs(stream, []string{
				"-f", "lavfi", "-i", "testsrc=size=640x360:rate=25:duration=3[out0];sine=duration=3[out1]",
			}, streamDir)
			if err != nil {
				t.Fatal(err)
			}
			// the second run is a restart into the same dir with all outputs already there,
			// which must overwrite them instead of exiting on ffmpeg's overwrite prompt
			for range 2 {
				if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
					t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
				}
			}

			for _, file := range []string{MASTER_PLAYLIST_NAME, "stream.m3u8"} {
				if !streamDir.Join(file).Exists() {
					t.Errorf("missing %s", file)
				}
			}
			segments, err := streamDir.ListDirMax(-1, "*.ts")
			if err != nil || len(segments) == 0 {
				t.Errorf("no hls segments: %v", err)
			}

			snapshot := streamDir.Join(SNAPSHOT_NAME)
			if snapshot.Exists() != stream.HasSnapshot() {
				t.Fatalf("snapshot exists %v, want %v", snapshot.Exists(), stream.HasSnapshot())
			}
			// the daily snapshot is written next to the live one, named after the current date
			daily, err := streamDir.ListDirMax(-1, "snapshot-*.jpg")
			if err != nil || (len(daily) == 1) != stream.HasSnapshot() {
				t.Fatalf("daily snapshots %v, %v, want one %v", daily, err, stream.HasSnapshot())
			}
			if !stream.HasSnapshot() {
				return
			}
			// the snapshot is taken after watermarks and scale
			wantWidth := "width=640"
			if stream.Scale != "" {
				wantWidth = "width=320"
			}
			out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=width", "-of", "default=noprint_wrappers=1", snapshot.AbsPath()).CombinedOutput()
			if err != nil || !strings.Contains(string(out), wantWidth) {
				t.Errorf("snapshot: want %s, got %v %s", wantWidth, err, out)
			}
		})
	}
}

func TestCheckFFmpegVersion(t *testing.T) {
	for out, wantOK := range map[string]bool{
		"ffmpeg version 9.1 Copyright (c) 2000-2026": true,
		"ffmpeg version n9.1.2 Copyright":            true,
		"ffmpeg version 9.1-static Copyright":        true,
		"ffmpeg version 10.0 Copyright":              true,
		"ffmpeg version N-117000-gabcdef Copyright":  true,
		"ffmpeg version 9.0 Copyright":               false,
		"ffmpeg version 7.1.1-1ubuntu1 Copyright":    false,
		"something else":                             false,
	} {
		if err := checkFFmpegVersion(out); (err == nil) != wantOK {
			t.Errorf("checkFFmpegVersion(%q) = %v, want ok %v", out, err, wantOK)
		}
	}

	// the installed ffmpeg must pass too, otherwise the server wouldn't start
	skipWithoutFFmpeg(t)
	out, err := exec.Command("ffmpeg", "-version").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkFFmpegVersion(string(out)); err != nil {
		t.Error(err)
	}
}
