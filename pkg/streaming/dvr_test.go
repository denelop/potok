package streaming

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/ungerik/go-fs"
)

func TestDVRPlaylist(t *testing.T) {
	// in-progress, tmp, dot and foreign files are never segments
	for _, name := range []string{"07-00-00_%t.ts", "07-00-00_6000000.ts.tmp", ".07-00-00_6000000.ts", "recording.m3u8", "07-00-00_+6.ts", "07-00-00.ts", "24-00-00_6000000.ts"} {
		if _, ok := parseDVRSegment("2025-01-15", name); ok {
			t.Errorf("parsed %q", name)
		}
	}
	if _, ok := parseDVRSegment("..", "07-00-00_6000000.ts"); ok {
		t.Error("parsed a non date day dir")
	}

	var segments []dvrSegment
	// two back to back, then the camera is down for a minute, given out of order like a dir listing may be
	for _, name := range []string{"07-01-12_2400000.ts", "07-00-00_6000000.ts", "07-00-06_6000000.ts"} {
		segment, ok := parseDVRSegment("2025-01-15", name)
		if !ok {
			t.Fatalf("not parsed %q", name)
		}
		segments = append(segments, segment)
	}

	want := `#EXTM3U
#EXT-X-VERSION:3
#EXT-X-PLAYLIST-TYPE:EVENT
#EXT-X-TARGETDURATION:6
#EXT-X-MEDIA-SEQUENCE:0
#EXT-X-PROGRAM-DATE-TIME:2025-01-15T07:00:00.000+01:00
#EXTINF:6.000000,
dvr/2025-01-15/07-00-00_6000000.ts
#EXT-X-PROGRAM-DATE-TIME:2025-01-15T07:00:06.000+01:00
#EXTINF:6.000000,
dvr/2025-01-15/07-00-06_6000000.ts
#EXT-X-DISCONTINUITY
#EXT-X-PROGRAM-DATE-TIME:2025-01-15T07:01:12.000+01:00
#EXTINF:2.400000,
dvr/2025-01-15/07-01-12_2400000.ts
`
	if got := dvrPlaylist(segments, false); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// once the window is over the playlist ends
	if got := dvrPlaylist(segments, true); !strings.HasSuffix(got, "#EXT-X-ENDLIST\n") {
		t.Errorf("no endlist:\n%s", got)
	}
}

func TestPruneDVR(t *testing.T) {
	config.DVR.Dir = fs.File(t.TempDir())
	timelapse := &StreamTimelapse{}
	timelapse.start, timelapse.end, _ = parseHours("07:00-22:00")
	config.Streams = []*Stream{{Name: "A", Timelapse: timelapse}}
	t.Cleanup(func() { config.DVR.Dir, config.Streams = "", nil })

	files := []string{
		"A/2025-01-14/12-00-00_6000000.ts", // yesterday, goes with its whole day
		"A/2025-01-15/06-59-54_6000000.ts", // before the window
		"A/2025-01-15/07-00-00_6000000.ts", // oldest of today, goes for the size cap
		"B/2025-01-15/06-00-00_6000000.ts", // removed camera, no window, oldest of today
		"A/2025-01-15/07-00-06_6000000.ts",
		"B/2025-01-15/07-00-12_6000000.ts",
		"A/2025-01-15/07-00-18_6000000.ts.tmp", // not a segment, left alone
	}
	for _, name := range files {
		file := config.DVR.Dir.Join(name)
		if err := file.Dir().MakeAllDirs(); err != nil {
			t.Fatal(err)
		}
		if err := file.WriteAllString("0123456789"); err != nil {
			t.Fatal(err)
		}
	}

	// noon in sarajevo, room for 2 segments of 10 bytes
	pruneDVR(time.Date(2025, 1, 15, 11, 0, 0, 0, time.UTC), 20)

	for i, name := range files {
		if exists, want := config.DVR.Dir.Join(name).Exists(), i >= 4; exists != want {
			t.Errorf("%s exists %v, want %v", name, exists, want)
		}
	}
	if config.DVR.Dir.Join("A", "2025-01-14").Exists() {
		t.Error("yesterday's dir kept")
	}
}

func TestDVRHandler(t *testing.T) {
	config.DVR.Dir = fs.File(t.TempDir())
	timelapse := &StreamTimelapse{}
	timelapse.start, timelapse.end, _ = parseHours("00:00-23:59")
	config.Streams = []*Stream{{Name: "A", Timelapse: timelapse}, {Name: "B"}}
	t.Cleanup(func() { config.DVR.Dir, config.Streams = "", nil })

	today := time.Now().In(timelapseLocation).Format(dateLayout)
	for _, name := range []string{"00-00-00_6000000.ts", "00-00-00_6000000.ts.tmp"} {
		file := config.DVR.Dir.Join("A", today, name)
		_ = file.Dir().MakeAllDirs()
		if err := file.WriteAllString("ts"); err != nil {
			t.Fatal(err)
		}
	}

	router := mux.NewRouter()
	router.HandleFunc(DVR_PLAYLIST_HTTP_PATH, DVRHandler)
	router.HandleFunc(DVR_SEGMENT_HTTP_PATH, DVRHandler)
	for path, want := range map[string]int{
		"/streaming/A/dvr.m3u8":                                  http.StatusOK,
		"/streaming/A/dvr/" + today + "/00-00-00_6000000.ts":     http.StatusOK,
		"/streaming/A/dvr/" + today + "/00-00-00_6000000.ts.tmp": http.StatusNotFound,
		// mux cleans dot segments with a redirect, the cleaned path goes through the same checks
		"/streaming/A/dvr/" + today + "/..%2F00-00-00_6000000.ts": http.StatusMovedPermanently,
		"/streaming/A/dvr/..%2F..%2FB/00-00-00_6000000.ts":        http.StatusMovedPermanently,
		// no timelapse, no dvr
		"/streaming/B/dvr.m3u8": http.StatusNotFound,
	} {
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest("GET", path, nil))
		if res.Code != want {
			t.Errorf("%s: got %d, want %d", path, res.Code, want)
		}
		if strings.HasSuffix(path, ".m3u8") && want == http.StatusOK &&
			(res.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(res.Body.String(), "dvr/"+today+"/00-00-00_6000000.ts\n")) {
			t.Errorf("playlist: %v\n%s", res.Header(), res.Body)
		}
	}
}
