package streaming

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ungerik/go-fs"
)

func TestStatsHandler(t *testing.T) {
	dir := fs.File(t.TempDir())
	config = Config{}
	config.Streaming.Dir = dir.Join("streams")
	config.Timelapse.Dir = dir.Join("timelapse")
	config.Streams = []*Stream{{Name: "Live Cam"}, {Name: "Dead Cam"}}

	// one fresh playlist, one stale, plus a film so the sizes are not all zero
	for name, age := range map[string]time.Duration{"Live Cam": time.Second, "Dead Cam": time.Minute} {
		playlist := config.Streaming.Dir.Join(name, "stream.m3u8")
		if err := playlist.Dir().MakeAllDirs(); err != nil {
			t.Fatal(err)
		}
		if err := playlist.WriteAllString("#EXTM3U"); err != nil {
			t.Fatal(err)
		}
		mtime := time.Now().Add(-age)
		if err := os.Chtimes(playlist.AbsPath(), mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	film := config.Timelapse.Dir.Join("videos", "Live Cam", "2025-01-15.mp4")
	if err := film.Dir().MakeAllDirs(); err != nil {
		t.Fatal(err)
	}
	if err := film.WriteAll(make([]byte, 1500)); err != nil {
		t.Fatal(err)
	}

	get := func(path string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		StatsHandler(res, httptest.NewRequest(http.MethodGet, path, nil))
		return res
	}

	// no env token means no stats at all, even with a token in the url
	t.Setenv(STATS_TOKEN_ENV, "")
	if res := get("/stats.json?token="); res.Code != http.StatusNotFound {
		t.Errorf("unset token: got %d", res.Code)
	}
	t.Setenv(STATS_TOKEN_ENV, "secret")
	for _, path := range []string{"/stats", "/stats.json", "/stats.yml?token=wrong"} {
		if res := get(path); res.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", path, res.Code)
		}
	}

	res := get("/stats.json?token=secret")
	if res.Code != http.StatusOK {
		t.Fatalf("json: got %d", res.Code)
	}
	var stats Stats
	if err := json.Unmarshal(res.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	// both dirs share the temp disk, which is labeled by its mount point and not by the first dir
	if len(stats.Disks) != 1 || len(stats.Disks[0].Dirs) != 2 || stats.Disks[0].Dirs[1] != (StatsDiskDir{"timelapse", config.Timelapse.Dir.AbsPath()}) {
		t.Errorf("disks: %+v", stats.Disks)
	}
	if mount := stats.Disks[0].Path; !strings.HasPrefix(dir.AbsPath(), mount) || mount == config.Streaming.Dir.AbsPath() {
		t.Errorf("disk path %q is not the mount point of %q", mount, dir.AbsPath())
	}
	if tl := stats.Usage.Timelapse; tl == nil || tl.Videos.Bytes != 1500 || tl.Videos.Human != "1.5 kB" || tl.Total.Bytes != 1500 {
		t.Errorf("timelapse usage: %+v", tl)
	}
	if stats.Usage.DVR != nil {
		t.Error("dvr usage without a dvr dir")
	}
	if len(stats.Streams) != 2 || !stats.Streams[0].Live || stats.Streams[1].Live {
		t.Errorf("streams: %+v", stats.Streams)
	}
	// the links are part of the data, not only the html page
	if links := stats.Streams[0].Links; len(links) != 1 || links[0] != (StatsLink{"Live playlist", "/streaming/Live%20Cam/playlist.m3u8"}) {
		t.Errorf("links: %+v", links)
	}

	if res := get("/stats.yaml?token=secret"); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "human: 1.5 kB") {
		t.Errorf("yaml: %d %s", res.Code, res.Body)
	}
	html := get("/stats?token=secret").Body.String()
	// no snapshot or timelapse configured, so the live playlist is the only link
	for _, want := range []string{`href="/streaming/Live%20Cam/playlist.m3u8"`, "Live Cam", `badge ok">live`, `badge critical">down`, "last update 6", "1.5 kB"} {
		if !strings.Contains(html, want) {
			t.Errorf("html misses %q", want)
		}
	}
}
