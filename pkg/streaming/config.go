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

// strftime pattern of the per day snapshot file inside the stream dir, e.g. snapshot-2025-01-15.jpg
const DAILY_SNAPSHOT_NAME = "snapshot-%Y-%m-%d.jpg"

// timelapse films and index are served from a separate base path because they live in timelapse.dir
const TIMELAPSE_HTTP_BASE_PATH = "/timelapse"
const TIMELAPSE_HTTP_PATH = TIMELAPSE_HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/{" + HTTP_PATH_FILE_PARAM + "}"
const TIMELAPSE_INDEX_NAME = "index.json"

// Config is the streaming part of the config file, the server reads the file and hands it to StartAll.
// Defaults and required fields are applied by the loader in cmd/server.
type Config struct {
	Streaming struct {
		// Dir holds the HLS files and snapshots, one sub dir per stream.
		Dir fs.File `yaml:"dir"`
		// DeleteContentsOnStart wipes each stream dir once on server start.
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

	Streams []*Stream `yaml:"streams"`
}

var (
	// named so the log prefix stays fixed instead of whatever golog derives from the package
	log = rootlog.NewNamedPackageLogger("stream")

	// set once by StartAll, tests set the fields they need directly
	config Config
)
