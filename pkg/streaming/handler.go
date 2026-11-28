package streaming

import (
	"encoding/json"
	"errors"
	iofs "io/fs"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/domonda/golog"
	"github.com/gorilla/mux"
	"github.com/ungerik/go-fs"
	"github.com/ungerik/go-httpx/httperr"
)

func Handler(res http.ResponseWriter, req *http.Request) {
	requestID := golog.GetOrCreateRequestUUID(req)
	res.Header().Set("X-Request-ID", golog.FormatUUID(requestID))
	// golog attribs are pointers built via constructors
	req = golog.RequestWithAttribs(req, golog.NewUUID("requestID", requestID))

	ctx := req.Context()

	vars := mux.Vars(req)
	streamName := vars[HTTP_PATH_STREAM_NAME_PARAM]
	file := vars[HTTP_PATH_FILE_PARAM]
	// only plain file names, no dirs or dot files (also keeps ffmpeg's snapshot.jpg.tmp out)
	if streamName == "" || file == "" || file != path.Base(file) || strings.HasPrefix(file, ".") {
		httperr.NotFound.ServeHTTP(res, req)
		return
	}

	log.DebugCtx(ctx, "Handling").
		Str("streamName", streamName).
		Str("file", file).
		Log()

	for _, stream := range config.Streams {
		if stream.Name == streamName {
			switch path.Ext(file) {
			case ".m3u8":
				res.Header().Add("content-type", "application/vnd.apple.mpegurl")
			case ".ts":
				res.Header().Add("content-type", "video/mp2t")
			case ".m4s":
				res.Header().Add("content-type", "video/mp4")
			case ".m4a":
				res.Header().Add("content-type", "audio/mp4")
			case ".m4v":
				res.Header().Add("content-type", "video/mp4")
			case ".mp4":
				res.Header().Add("content-type", "video/mp4")
			case ".jpg":
				// the snapshot is overwritten in place every 30s, so always revalidate
				res.Header().Add("content-type", "image/jpeg")
				res.Header().Set("Cache-Control", "no-cache")
			default:
				httperr.NotFound.ServeHTTP(res, req)
				return
			}

			serveFile(res, req, config.Streaming.Dir.Join(streamName, file))
			return
		}
	}

	httperr.NotFound.ServeHTTP(res, req)
}

// TimelapseHandler serves the daily timelapse films, the daily snapshots and an index.json of the available dates
// for streams that have a timelapse configured.
func TimelapseHandler(res http.ResponseWriter, req *http.Request) {
	requestID := golog.GetOrCreateRequestUUID(req)
	res.Header().Set("X-Request-ID", golog.FormatUUID(requestID))
	// golog attribs are pointers built via constructors
	req = golog.RequestWithAttribs(req, golog.NewUUID("requestID", requestID))

	ctx := req.Context()

	vars := mux.Vars(req)
	streamName := vars[HTTP_PATH_STREAM_NAME_PARAM]
	file := vars[HTTP_PATH_FILE_PARAM]
	if streamName == "" || file == "" || file != path.Base(file) {
		httperr.NotFound.ServeHTTP(res, req)
		return
	}

	log.DebugCtx(ctx, "Handling timelapse").
		Str("streamName", streamName).
		Str("file", file).
		Log()

	for _, stream := range config.Streams {
		if stream.Name == streamName && stream.Timelapse != nil {
			videosDir := config.Timelapse.Dir.Join("videos", streamName)

			if file == TIMELAPSE_INDEX_NAME {
				dates, err := timelapseDates(streamName)
				if err != nil {
					httperr.WriteInternalServerError(err, res)
					return
				}

				res.Header().Set("content-type", "application/json")
				res.Header().Set("Cache-Control", "no-cache")
				_ = json.NewEncoder(res).Encode(dates)
				return
			}

			// only finished films named YYYY-MM-DD.mp4, never the .tmp of a film being built
			date, isMP4 := strings.CutSuffix(file, ".mp4")
			if _, err := time.Parse(dateLayout, date); err == nil && isMP4 {
				res.Header().Add("content-type", "video/mp4")
				serveFile(res, req, videosDir.Join(file))
				return
			}
			// daily snapshots named YYYY-MM-DD.jpg, today's one still changes until the middle of the window
			date, isJPG := strings.CutSuffix(file, ".jpg")
			if _, err := time.Parse(dateLayout, date); err == nil && isJPG {
				res.Header().Add("content-type", "image/jpeg")
				res.Header().Set("Cache-Control", "no-cache")
				serveFile(res, req, config.Timelapse.Dir.Join("snapshots", streamName, file))
				return
			}
			httperr.NotFound.ServeHTTP(res, req)
			return
		}
	}

	httperr.NotFound.ServeHTTP(res, req)
}

// timelapseDates lists the dates (YYYY-MM-DD, ascending) that have a finished film for streamName.
// built from the dir listing on every call, it's tiny and always fresh this way
func timelapseDates(streamName string) ([]string, error) {
	videosDir := config.Timelapse.Dir.Join("videos", streamName)
	dates := []string{}
	if videosDir.IsDir() {
		err := videosDir.ListDir(func(film fs.File) error {
			date := strings.TrimSuffix(film.Name(), ".mp4")
			if _, err := time.Parse(dateLayout, date); err == nil {
				dates = append(dates, date)
			}
			return nil
		}, "*.mp4")
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(dates)
	return dates, nil
}

// serveFile serves a local file with http.ServeContent so Range requests and
// Content-Length work (safari won't play mp4 without ranges).
func serveFile(res http.ResponseWriter, req *http.Request, file fs.File) {
	f, err := os.Open(file.AbsPath())
	if errors.Is(err, iofs.ErrNotExist) {
		httperr.NotFound.ServeHTTP(res, req)
		return
	}
	if err != nil {
		httperr.WriteInternalServerError(err, res)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		httperr.WriteInternalServerError(err, res)
		return
	}
	if info.IsDir() {
		httperr.NotFound.ServeHTTP(res, req)
		return
	}

	http.ServeContent(res, req, file.Name(), info.ModTime(), f)
}
