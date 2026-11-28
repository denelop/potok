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

	config.TimelapseDir = fs.File(t.TempDir())
	t.Cleanup(func() { config.TimelapseDir = "" })

	// spaces, a quote and glob chars, all of which must survive the ffconcat list
	stream := &Stream{Name: "My 'Camera' [*?]", Timelapse: &StreamTimelapse{}}
	stream.Timelapse.start, stream.Timelapse.end, _ = parseHours("07:00-22:00")

	// a full day with 30 frames and a day with one frame short of a second of film
	for date, count := range map[string]string{"2025-01-14": "30", "2025-01-15": "24"} {
		dayDir := config.TimelapseDir.Join("frames", stream.Name, date)
		if err := dayDir.MakeAllDirs(); err != nil {
			t.Fatal(err)
		}
		// frames named like the frame copier does, 07-00-00.jpg, 07-01-00.jpg, ...
		runFFmpeg(t, "-f", "lavfi", "-i", "testsrc=size=640x360:rate=1", "-frames:v", count, "-q:v", "2", dayDir.AbsPath()+"/07-%02d-00.jpg")
	}

	buildTimelapseFilms(context.Background(), []*Stream{stream})

	videosDir := config.TimelapseDir.Join("videos", stream.Name)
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
