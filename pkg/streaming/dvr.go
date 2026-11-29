package streaming

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/domonda/golog"
	"github.com/gorilla/mux"
	"github.com/ungerik/go-fs"
	"github.com/ungerik/go-httpx/httperr"
)

const (
	// Europe/Sarajevo as a posix TZ rule, ffmpeg names the dvr segments in this zone and
	// the rule works on hosts without a zoneinfo database
	dvrTZ = "CET-1CEST,M3.5.0,M10.5.0/3"
	// how often the dvr retention runs
	dvrPruneInterval = time.Minute
	// segments further apart than this from the end of the previous one get a discontinuity,
	// names only have second precision and an ffmpeg restart waits 3s alone
	dvrMaxGap = 2 * time.Second
	// segments leave the playlist this long before they're deleted, so a player holding a
	// slightly old playlist doesn't 404 on a segment it was just offered
	dvrDeleteGrace = 2 * time.Minute
)

// dvrHidden holds the segments the size cap picked (by abs path) with the time they were picked.
// the playlist leaves them out right away, the pruner deletes them once dvrDeleteGrace passed.
// shortcut: in memory only, a server restart just restarts the grace
var dvrHidden = struct {
	sync.Mutex
	since map[string]time.Time
}{since: map[string]time.Time{}}

// dvrSegment is a finished dvr segment, parsed from its file name.
type dvrSegment struct {
	date     string
	name     string
	start    time.Time
	duration time.Duration
}

// dvrDir is the dir of the dvr segments of stream, empty when the stream has no dvr.
// the dvr reuses the timelapse hours window, so only streams with a timelapse get it
func dvrDir(stream *Stream) fs.File {
	if config.DVR.Dir == "" || stream.Timelapse == nil {
		return ""
	}
	return config.DVR.Dir.Join(stream.Name)
}

// parseDVRSegment parses a finished segment named HH-MM-SS_<duration in microseconds>.ts inside
// the day dir date (YYYY-MM-DD). anything else (tmp files, dot files, the muxer playlist) is not ok,
// which also makes it the path validation of the segment handler
func parseDVRSegment(date, name string) (segment dvrSegment, ok bool) {
	base, isTS := strings.CutSuffix(name, ".ts")
	clock, micros, hasDuration := strings.Cut(base, "_")
	if !isTS || !hasDuration {
		return segment, false
	}
	start, err := time.ParseInLocation(dateLayout+" 15-04-05", date+" "+clock, timelapseLocation)
	if err != nil {
		return segment, false
	}
	// unsigned, so no sign or other junk passes
	duration, err := strconv.ParseUint(micros, 10, 63)
	if err != nil || duration == 0 {
		return segment, false
	}
	return dvrSegment{date: date, name: name, start: start, duration: time.Duration(duration) * time.Microsecond}, true
}

// startDVR runs the dvr retention every minute (and once right away) in the background.
func startDVR(ctx context.Context) {
	go func() {
		for {
			pruneDVR(time.Now(), config.DVR.MaxSizeGB*gigabyte)

			select {
			case <-ctx.Done():
				return
			case <-time.After(dvrPruneInterval):
			}
		}
	}()
}

// pruneDVR applies the dvr retention to everything in dvr.dir (also cameras no longer in the config):
// days before today go completely, segments outside their stream's hours window go, and then the
// oldest segments across all cameras go while the total is above maxSize bytes.
func pruneDVR(now time.Time, maxSize int64) {
	now = now.In(timelapseLocation)
	// yesterday's playlist is gone at midnight, its segments stay for the grace so players finish their requests
	lastKeptDay := now.Add(-dvrDeleteGrace).Format(dateLayout)

	var toDelete, segments []timelapseEntry
	// layout is <name>/<date>/<HH-MM-SS>_<duration>.ts
	cameraDirs, err := config.DVR.Dir.ListDirMax(-1)
	if err != nil && config.DVR.Dir.Exists() {
		log.Error("Listing dvr dir").Err(err).Log()
	}
	for _, cameraDir := range cameraDirs {
		// removed cameras have no window, their segments only go at the end of the day or by size
		var timelapse *StreamTimelapse
		for _, stream := range config.Streams {
			if stream.Name == cameraDir.Name() {
				timelapse = stream.Timelapse
			}
		}
		dayDirs, _ := cameraDir.ListDirMax(-1)
		for _, dayDir := range dayDirs {
			date := dayDir.Name()
			if _, err := time.Parse(dateLayout, date); err != nil || !dayDir.IsDir() {
				continue
			}
			// segments are kept until the end of their day, iso dates compare fine as strings
			if date < lastKeptDay {
				toDelete = append(toDelete, timelapseEntry{file: dayDir, date: date})
				continue
			}
			files, _ := dayDir.ListDirMax(-1)
			for _, file := range files {
				segment, ok := parseDVRSegment(date, file.Name())
				if !ok {
					continue
				}
				// the date plus the HH-MM-SS name sorts oldest first across all cameras in pruneSelect
				entry := timelapseEntry{file: file, date: date + " " + file.Name(), size: file.Size()}
				// ffmpeg records around the clock, everything outside the window is dropped here
				if timelapse != nil && !timelapse.InWindow(segment.start) {
					toDelete = append(toDelete, entry)
					continue
				}
				segments = append(segments, entry)
			}
		}
	}

	// no age cutoff and no free space floor, only the size cap. capped segments are hidden from the
	// playlist first and only deleted once they've been hidden for the grace
	dvrHidden.Lock()
	since := map[string]time.Time{}
	for _, entry := range pruneSelect(segments, "", maxSize, 0, 0) {
		path := entry.file.AbsPath()
		hiddenAt, ok := dvrHidden.since[path]
		if !ok {
			hiddenAt = now
		}
		if now.Sub(hiddenAt) >= dvrDeleteGrace {
			toDelete = append(toDelete, entry)
			continue
		}
		since[path] = hiddenAt
	}
	dvrHidden.since = since
	dvrHidden.Unlock()

	for _, entry := range toDelete {
		log.Debug("Deleting dvr entry").Str("path", entry.file.AbsPath()).Log()
		if err := entry.file.RemoveRecursive(); err != nil {
			log.Error("Deleting dvr entry").Str("path", entry.file.AbsPath()).Err(err).Log()
		}
	}
}

// dvrPlaylist builds an EVENT playlist of segments (all of one day). gaps between segments
// (camera down, ffmpeg restarts with fresh timestamps) get a discontinuity, and ended adds
// the endlist once the window of the day is over.
func dvrPlaylist(segments []dvrSegment, ended bool) string {
	segments = append([]dvrSegment(nil), segments...)
	sort.Slice(segments, func(i, j int) bool { return segments[i].start.Before(segments[j].start) })

	// the target duration must not be below any rounded EXTINF
	targetDuration := 1.0
	for _, segment := range segments {
		targetDuration = max(targetDuration, math.Ceil(segment.duration.Seconds()))
	}

	var b strings.Builder
	// every segment starts on a keyframe (fixed gop, no scene cut keyframes), independent segments
	// tells players they can start decoding at any of them
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n", int(targetDuration))
	for i, segment := range segments {
		if i > 0 {
			prev := segments[i-1]
			gap := segment.start.Sub(prev.start.Add(prev.duration))
			if gap > dvrMaxGap || gap < -dvrMaxGap {
				b.WriteString("#EXT-X-DISCONTINUITY\n")
			}
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", segment.start.Format("2006-01-02T15:04:05.000Z07:00"))
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n", segment.duration.Seconds())
		// relative to /streaming/<name>/dvr.m3u8, so it resolves to the segment route
		fmt.Fprintf(&b, "dvr/%s/%s\n", segment.date, segment.name)
	}
	if ended {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return b.String()
}

// DVRHandler serves the dvr playlist of today (dvr.m3u8) and the segments it references
// for streams with a dvr, 404 for every other stream.
func DVRHandler(res http.ResponseWriter, req *http.Request) {
	requestID := golog.GetOrCreateRequestUUID(req)
	res.Header().Set("X-Request-ID", golog.FormatUUID(requestID))
	// golog attribs are pointers built via constructors
	req = golog.RequestWithAttribs(req, golog.NewUUID("requestID", requestID))

	ctx := req.Context()

	vars := mux.Vars(req)
	streamName := vars[HTTP_PATH_STREAM_NAME_PARAM]
	date := vars[DVR_PATH_DATE_PARAM]
	file := vars[HTTP_PATH_FILE_PARAM]

	log.DebugCtx(ctx, "Handling dvr").
		Str("streamName", streamName).
		Str("date", date).
		Str("file", file).
		Log()

	for _, stream := range config.Streams {
		dir := dvrDir(stream)
		if stream.Name != streamName || dir == "" {
			continue
		}

		// the segment route, only finished segment names in a day dir pass parseDVRSegment
		// (no traversal, dot or tmp files)
		if file != "" {
			if _, ok := parseDVRSegment(date, file); !ok {
				break
			}
			res.Header().Add("content-type", "video/mp2t")
			serveFile(res, req, dir.Join(date, file))
			return
		}

		// the playlist route, built from the day dir on every request since it's only
		// fetched when a viewer starts seeking
		now := time.Now().In(timelapseLocation)
		today := now.Format(dateLayout)
		dayDir := dir.Join(today)
		files, err := dayDir.ListDirMax(-1, "*.ts")
		if err != nil && dayDir.Exists() {
			httperr.WriteInternalServerError(err, res)
			return
		}
		var segments []dvrSegment
		dvrHidden.Lock()
		for _, f := range files {
			// the pruner only runs once a minute, keep segments outside the window out right away.
			// segments the size cap picked are left out too, they get deleted after the grace
			_, hidden := dvrHidden.since[f.AbsPath()]
			if segment, ok := parseDVRSegment(today, f.Name()); ok && !hidden && stream.Timelapse.InWindow(segment.start) {
				segments = append(segments, segment)
			}
		}
		dvrHidden.Unlock()
		// nothing recorded yet today (before the window, camera down), players can't do anything with an empty playlist
		if len(segments) == 0 {
			break
		}
		res.Header().Set("content-type", "application/vnd.apple.mpegurl")
		res.Header().Set("Cache-Control", "no-cache")
		_, _ = res.Write([]byte(dvrPlaylist(segments, stream.Timelapse.WindowOver(today, now))))
		return
	}

	httperr.NotFound.ServeHTTP(res, req)
}
