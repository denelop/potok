package main

import (
	"os"
	"time"

	"github.com/denelop/potok/pkg/streaming"
	"github.com/domonda/go-errs"
	"github.com/ungerik/go-fs"
	// maintained fork of gopkg.in/yaml.v3, same api
	"go.yaml.in/yaml/v3"
)

// Config is the whole config file, the server section plus everything the streaming package needs.
type Config struct {
	Server struct {
		Port           int      `yaml:"port"`
		TLSPort        int      `yaml:"tls_port"`
		Domains        []string `yaml:"domains"`
		CertDir        fs.File  `yaml:"cert_dir"`
		AllowedOrigins []string `yaml:"allowed_origins"`
	} `yaml:"server"`

	// streaming, timelapse and streams sit at the top level of the file next to server
	streaming.Config `yaml:",inline"`
}

var config Config

// loadConfig reads the file at $POTOK_CONFIG or ./potok.yml into config,
// applies the defaults and fails on unknown keys so typos don't go unnoticed
func loadConfig() error {
	path := os.Getenv("POTOK_CONFIG")
	if path == "" {
		path = "potok.yml"
	}
	file, err := os.Open(path)
	if err != nil {
		return errs.Errorf("reading config file (set POTOK_CONFIG or put potok.yml in the working directory): %w", err)
	}
	defer file.Close()

	// defaults go in before decoding, yaml only overwrites the keys present in the file.
	// starts from zero so a second load (tests) doesn't keep values of the previous file
	config = Config{}
	config.Server.Port = 53030
	config.Timelapse.KeepFrames = 48 * time.Hour
	config.Timelapse.KeepVideos = 9600 * time.Hour // 400 days
	config.Timelapse.MaxSizeGB = 50
	config.Timelapse.MinFreeGB = 10
	config.DVR.MaxSizeGB = 25

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	err = decoder.Decode(&config)
	if err != nil {
		return errs.Errorf("parsing config file %s: %w", path, err)
	}

	if config.Streaming.Dir == "" {
		return errs.New("streaming.dir is required")
	}
	// timelapse needs somewhere to keep frames and films, outside the stream dirs that get wiped
	for _, stream := range config.Streams {
		if stream.Timelapse != nil && config.Timelapse.Dir == "" {
			return errs.New("timelapse.dir is required when a stream has a timelapse")
		}
	}
	// dvr is optional, but a cap of 0 or less would delete every segment right after it's written
	if config.DVR.Dir != "" && config.DVR.MaxSizeGB <= 0 {
		return errs.New("dvr.max_size must be positive when dvr.dir is set")
	}
	return nil
}
