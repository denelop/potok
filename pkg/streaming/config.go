package streaming

import (
	"time"

	rootlog "github.com/domonda/golog/log"
	"github.com/ungerik/go-fs"
)

const HTTP_PATH_STREAM_NAME_PARAM = "streamName"
const HTTP_PATH_FILE_PARAM = "file"
const HTTP_BASE_PATH = "/streaming"
const HTTP_PATH = HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/{" + HTTP_PATH_FILE_PARAM + "}"

const MASTER_PLAYLIST_NAME = "playlist.m3u8"

// snapshot file inside the stream dir, served next to the hls files
const SNAPSHOT_NAME = "snapshot.jpg"

// timelapse films and index are served from a separate base path because they live in timelapse.dir
const TIMELAPSE_HTTP_BASE_PATH = "/timelapse"
const TIMELAPSE_HTTP_PATH = TIMELAPSE_HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/{" + HTTP_PATH_FILE_PARAM + "}"
const TIMELAPSE_INDEX_NAME = "index.json"

// the dvr playlist sits next to the live one, its segments are served from the dvr.dir day dirs below it
const DVR_PATH_DATE_PARAM = "date"
const DVR_PLAYLIST_HTTP_PATH = HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/dvr.m3u8"
const DVR_SEGMENT_HTTP_PATH = HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/dvr/{" + DVR_PATH_DATE_PARAM + "}/{" + HTTP_PATH_FILE_PARAM + "}"

// Config is the streaming part of the config file, the server reads the file and hands it to StartAll.
// Defaults and required fields are applied by the loader in cmd/server.
type Config struct {
	Streaming struct {
		// Dir holds the HLS files and snapshots, one sub dir per stream.
		Dir fs.File `yaml:"dir"`
		// DeleteContentsOnStart wipes each stream dir except the snapshot once on server start.
		DeleteContentsOnStart bool `yaml:"delete_contents_on_start"`
	} `yaml:"streaming"`

	// Timelapse configures the storage of timelapse frames and films,
	// the dir is only required when a stream has a timelapse.
	Timelapse struct {
		Dir        fs.File       `yaml:"dir"`
		KeepFrames time.Duration `yaml:"keep_frames"`
		KeepVideos time.Duration `yaml:"keep_videos"`
		MaxSizeGB  int64         `yaml:"max_size"`
		MinFreeGB  int64         `yaml:"min_free"`
	} `yaml:"timelapse"`

	// DVR configures the daytime recording that viewers seek back in. It is off without a dir and
	// only covers streams with a timelapse, because it reuses their hours window.
	DVR struct {
		// Dir holds the segments, one sub dir per stream and day. It sits outside streaming.dir
		// so delete_contents_on_start keeps the recording of the day.
		Dir fs.File `yaml:"dir"`
		// MaxSizeGB caps the total size of all segments, the oldest ones are deleted first.
		MaxSizeGB int64 `yaml:"max_size"`
	} `yaml:"dvr"`

	Streams []*Stream `yaml:"streams"`
}

var (
	// named so the log prefix stays fixed instead of whatever golog derives from the package
	log = rootlog.NewNamedPackageLogger("stream")

	// set once by StartAll, tests set the fields they need directly
	config Config
)
