package streaming

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	// embedded tz database so the window works on hosts without system zoneinfo
	_ "time/tzdata"

	"github.com/ungerik/go-fs"
)

const dateLayout = "2006-01-02"

const (
	// how often a snapshot is copied into the timelapse frames
	timelapseFrameInterval = time.Minute
	// snapshots older than this mean the camera is down, those frames are skipped
	timelapseMaxSnapshotAge = 45 * time.Second
	// film fps, also the minimum frame count for a day to get a film at all
	timelapseFPS = 25
	gigabyte     = int64(1) << 30
)

// all timelapse wall clock times (windows, dates, frame names) are local to this zone
var timelapseLocation = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Sarajevo")
	if err != nil {
		panic(err)
	}
	return loc
}()

// timelapseEntry is a frame date dir or a film found on disk.
type timelapseEntry struct {
	file fs.File
	date string
	size int64
}

// startTimelapse runs the frame copier and the hourly film builder + retention in the background.
func startTimelapse(ctx context.Context, timelapseStreams []*Stream) {
	go func() {
		ticker := time.NewTicker(timelapseFrameInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			now := time.Now().In(timelapseLocation)
			for _, stream := range timelapseStreams {
				// the daily snapshot follows the live one from midnight until the middle of the window
				// and then stops, so a day always has one and ends up with a daylight frame. a day without
				// one (server started after the middle) gets the first fresh snapshot, which then stays. it lives in
				// timelapse.dir so streaming.delete_contents_on_start keeps it
				snapshotsDir := config.Timelapse.Dir.Join("snapshots", stream.Name)
				daily := snapshotsDir.Join(now.Format(dateLayout) + ".jpg")
				writeDaily := stream.Timelapse.BeforeMiddle(now) || !daily.Exists()
				inWindow := stream.Timelapse.InWindow(now)
				if !inWindow && !writeDaily {
					continue
				}
				snapshot := config.Streaming.Dir.Join(stream.Name, SNAPSHOT_NAME)
				// a stale snapshot means ffmpeg is down, don't fill the film with the same frame
				if info := snapshot.Info(); !info.Exists || now.Sub(info.Modified) > timelapseMaxSnapshotAge {
					continue
				}
				data, err := snapshot.ReadAll()
				if err != nil {
					log.Error("Reading snapshot for timelapse frame").Str("stream", stream.Name).Err(err).Log()
					continue
				}
				// write to tmp then rename so the film builder never picks up a partial jpg
				if inWindow {
					dir := config.Timelapse.Dir.Join("frames", stream.Name, now.Format(dateLayout))
					frame := dir.Join(now.Format("15-04-05") + ".jpg")
					tmp := dir.Join(frame.Name() + ".tmp")
					err = dir.MakeAllDirs()
					if err == nil {
						err = tmp.WriteAll(data)
					}
					if err == nil {
						err = os.Rename(tmp.AbsPath(), frame.AbsPath())
					}
					if err != nil {
						log.Error("Writing timelapse frame").Str("stream", stream.Name).Err(err).Log()
					}
				}

				// the .tmp name is never served by the handler
				if writeDaily {
					tmp := snapshotsDir.Join(daily.Name() + ".tmp")
					err = snapshotsDir.MakeAllDirs()
					if err == nil {
						err = tmp.WriteAll(data)
					}
					if err == nil {
						err = os.Rename(tmp.AbsPath(), daily.AbsPath())
					}
					if err != nil {
						log.Error("Writing daily snapshot").Str("stream", stream.Name).Err(err).Log()
					}
				}
			}
		}
	}()

	go func() {
		for {
			buildTimelapseFilms(ctx, timelapseStreams)
			pruneTimelapse(ctx)

			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Hour):
			}
		}
	}()
}

// buildTimelapseFilms builds a film for every frames day whose window is over and which has no film yet.
// streams go one after another so only one niced ffmpeg runs at a time.
func buildTimelapseFilms(ctx context.Context, timelapseStreams []*Stream) {
	for _, stream := range timelapseStreams {
		framesDir := config.Timelapse.Dir.Join("frames", stream.Name)
		videosDir := config.Timelapse.Dir.Join("videos", stream.Name)
		if !framesDir.IsDir() {
			continue
		}
		dayDirs, err := framesDir.ListDirMax(-1)
		if err != nil {
			log.Error("Listing timelapse frames").Str("stream", stream.Name).Err(err).Log()
			continue
		}
		for _, dayDir := range dayDirs {
			date := dayDir.Name()
			if _, err := time.Parse(dateLayout, date); err != nil || !dayDir.IsDir() {
				continue
			}
			film := videosDir.Join(date + ".mp4")
			if film.Exists() || !stream.Timelapse.WindowOver(date, time.Now().In(timelapseLocation)) {
				continue
			}
			frames, err := dayDir.ListDirMax(-1, "*.jpg")
			if err != nil {
				log.Error("Listing timelapse day frames").Str("stream", stream.Name).Str("date", date).Err(err).Log()
				continue
			}
			// less than a second of film isn't worth it, retention removes the frames later anyway
			if len(frames) < timelapseFPS {
				continue
			}

			err = videosDir.MakeAllDirs()
			if err != nil {
				log.Error("Creating timelapse videos dir").Str("stream", stream.Name).Err(err).Log()
				continue
			}
			// the .tmp output keeps half built films out of index.json and the http handler
			tmp := videosDir.Join(date + ".mp4.tmp")
			// frames go through an ffconcat list instead of an image2 glob so any stream name works,
			// names are HH-MM-SS so sorting them is chronological
			sort.Slice(frames, func(i, j int) bool { return frames[i].Name() < frames[j].Name() })
			list := "ffconcat version 1.0\n"
			for _, frame := range frames {
				// single quoted, a ' inside closes the quote, adds an escaped ' and reopens
				list += "file '" + strings.ReplaceAll(frame.AbsPath(), "'", `'\''`) + "'\n"
			}
			listFile := videosDir.Join(date + ".ffconcat.tmp")
			err = listFile.WriteAllString(list)
			if err != nil {
				log.Error("Writing timelapse frames list").Str("stream", stream.Name).Str("date", date).Err(err).Log()
				continue
			}
			cmd := exec.CommandContext(ctx, "nice", "-n", "19", "ffmpeg",
				"-y", "-nostats", "-loglevel", "warning",
				// input -r gives every frame of the list a constant 1/25s timestamp,
				// safe 0 allows the absolute paths in the list
				"-r", fmt.Sprint(timelapseFPS),
				"-f", "concat", "-safe", "0", "-i", listFile.AbsPath(),
				"-vf", "scale=1920:-2",
				"-c:v", "libx264",
				"-preset", "veryfast",
				"-pix_fmt", "yuv420p",
				"-movflags", "+faststart",
				"-f", "mp4",
				tmp.AbsPath(),
			)
			log.Info("Building timelapse film").Str("stream", stream.Name).Str("date", date).Int("frames", len(frames)).Log()
			out, err := cmd.CombinedOutput()
			_ = listFile.Remove()
			if err == nil {
				err = os.Rename(tmp.AbsPath(), film.AbsPath())
			}
			if err != nil {
				log.Error("Building timelapse film").Str("stream", stream.Name).Str("date", date).Str("out", string(out)).Err(err).Log()
				_ = tmp.Remove()
			}
		}
	}
}

// pruneTimelapse applies retention to everything on disk (not just the configured streams,
// so removed or renamed cameras age out too).
func pruneTimelapse(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := time.Now()

	var frameDirs, films []timelapseEntry
	// layout is frames/<name>/<date>/ and videos/<name>/<date>.mp4
	for _, kind := range []string{"frames", "videos"} {
		cameraDirs, err := config.Timelapse.Dir.Join(kind).ListDirMax(-1)
		if err != nil && config.Timelapse.Dir.Join(kind).Exists() {
			log.Error("Listing timelapse dir").Str("kind", kind).Err(err).Log()
		}
		for _, cameraDir := range cameraDirs {
			entries, _ := cameraDir.ListDirMax(-1)
			for _, entry := range entries {
				date, isMP4 := strings.CutSuffix(entry.Name(), ".mp4")
				if _, err := time.Parse(dateLayout, date); err != nil {
					continue
				}
				if kind == "frames" && entry.IsDir() {
					frameDirs = append(frameDirs, timelapseEntry{file: entry, date: date})
				}
				if kind == "videos" && isMP4 {
					films = append(films, timelapseEntry{file: entry, date: date, size: entry.Size()})
				}
			}
		}
	}

	toDelete := pruneSelect(frameDirs, timelapseCutoff(now, config.Timelapse.KeepFrames), math.MaxInt64, 0, 0)

	var stat syscall.Statfs_t
	free := int64(math.MaxInt64)
	if err := syscall.Statfs(config.Timelapse.Dir.AbsPath(), &stat); err != nil {
		log.Error("Reading free disk space of timelapse dir").Err(err).Log()
	} else {
		free = int64(stat.Bavail) * int64(stat.Bsize)
	}
	toDelete = append(toDelete, pruneSelect(
		films,
		timelapseCutoff(now, config.Timelapse.KeepVideos),
		config.Timelapse.MaxSizeGB*gigabyte,
		free,
		config.Timelapse.MinFreeGB*gigabyte,
	)...)

	for _, entry := range toDelete {
		log.Info("Deleting old timelapse entry").Str("path", entry.file.AbsPath()).Log()
		if err := entry.file.RemoveRecursive(); err != nil {
			log.Error("Deleting old timelapse entry").Str("path", entry.file.AbsPath()).Err(err).Log()
		}
	}
}

// timelapseCutoff is the oldest date (YYYY-MM-DD) that survives a keep duration at now.
func timelapseCutoff(now time.Time, keep time.Duration) string {
	return now.In(timelapseLocation).Add(-keep).Format(dateLayout)
}

// pruneSelect returns the entries to delete: everything dated before cutoff, then the oldest
// remaining ones while their total size is above maxSize or free disk space is below minFree.
// every deletion is assumed to free its size on disk.
func pruneSelect(entries []timelapseEntry, cutoff string, maxSize, free, minFree int64) (toDelete []timelapseEntry) {
	sorted := append([]timelapseEntry(nil), entries...)
	// oldest first across all cameras, iso dates sort fine as strings
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].date < sorted[j].date })

	var total int64
	for _, entry := range sorted {
		total += entry.size
	}
	for _, entry := range sorted {
		if entry.date >= cutoff && total <= maxSize && free >= minFree {
			break
		}
		toDelete = append(toDelete, entry)
		total -= entry.size
		free += entry.size
	}
	return toDelete
}
