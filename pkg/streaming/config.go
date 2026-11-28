package streaming

import (
	"time"

	"github.com/denelop/potok/pkg/env"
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

// timelapse films and index are served from a separate base path because they live in TIMELAPSE_DIR
const TIMELAPSE_HTTP_BASE_PATH = "/timelapse"
const TIMELAPSE_HTTP_PATH = TIMELAPSE_HTTP_BASE_PATH + "/{" + HTTP_PATH_STREAM_NAME_PARAM + "}/{" + HTTP_PATH_FILE_PARAM + "}"
const TIMELAPSE_INDEX_NAME = "index.json"

var (
	// named so the log prefix stays fixed instead of whatever golog derives from the package
	log = rootlog.NewNamedPackageLogger("stream")

	config struct {
		StreamFile            fs.File `env:"STREAMING_STREAMS_FILE,required"`
		Dir                   fs.File `env:"STREAMING_DIR,required"`
		DeleteContentsOnStart bool    `env:"STREAMING_DELETE_CONTENTS_ON_START"`

		// timelapse storage, the dir is only required when a stream has a timelapse (checked in StartAll)
		TimelapseDir        fs.File       `env:"TIMELAPSE_DIR"`
		TimelapseKeepFrames time.Duration `env:"TIMELAPSE_KEEP_FRAMES" envDefault:"48h"`
		TimelapseKeepVideos time.Duration `env:"TIMELAPSE_KEEP_VIDEOS" envDefault:"9600h"` // 400 days
		TimelapseMaxSizeGB  int64         `env:"TIMELAPSE_MAX_SIZE" envDefault:"50"`
		TimelapseMinFreeGB  int64         `env:"TIMELAPSE_MIN_FREE" envDefault:"10"`
	}
)

// loadConfig parses the env into config, called by StartAll and not in init
// so importing the package (or testing it) doesn't need the env set up
func loadConfig() error {
	err := env.Parse(&config)
	if err != nil {
		return err
	}

	log.Debug("Configured").
		StructFields(config).
		Log()
	return nil
}
