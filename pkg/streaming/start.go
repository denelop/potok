package streaming

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/domonda/go-errs"
	"github.com/ungerik/go-fs"
)

// StartAll starts all streams of the given config, which the caller already loaded and validated.
func StartAll(ctx context.Context, cfg Config) (err error) {
	log := log.With().Ctx(ctx).SubLogger()

	log.Info("Starting all").
		Log()

	// kept package wide because the handlers and the timelapse loop read it too
	config = cfg

	// fail fast instead of crash looping ffmpeg on options an older version doesn't know
	version, err := exec.CommandContext(ctx, "ffmpeg", "-version").Output()
	if err != nil {
		return errs.Errorf("running ffmpeg -version: %w", err)
	}
	err = checkFFmpegVersion(string(version))
	if err != nil {
		return err
	}

	// timelapse dir presence is checked by the config loader, this only picks the streams for the loop
	var timelapseStreams []*Stream
	for _, stream := range config.Streams {
		if stream.Timelapse != nil {
			timelapseStreams = append(timelapseStreams, stream)
		}
	}

	for _, stream := range config.Streams {
		// wipe the stream dir once per server start and not on every ffmpeg restart,
		// so a crashing camera keeps its last snapshot around
		streamDir := config.Streaming.Dir.Join(stream.Name)
		if config.Streaming.DeleteContentsOnStart && streamDir.Exists() {
			// snapshot.jpg stays so the snapshot url keeps serving the last image until ffmpeg writes a fresh one
			err = streamDir.ListDirContext(ctx, func(file fs.File) error {
				if file.Name() == SNAPSHOT_NAME {
					return nil
				}
				return file.RemoveRecursiveContext(ctx)
			})
			if err != nil {
				return err
			}
		}

		err = Start(ctx, stream)
		if err != nil {
			return err
		}
	}

	if len(timelapseStreams) > 0 {
		startTimelapse(ctx, timelapseStreams)
	}
	// retention runs over the whole dvr dir, so it also clears cameras removed from the config
	if config.DVR.Dir != "" {
		startDVR(ctx)
	}

	return nil
}

// checkFFmpegVersion returns an error if the `ffmpeg -version` output is older than 9.1.
// git builds ("N-12345-g...") have no comparable version and pass
func checkFFmpegVersion(versionOutput string) error {
	// first line looks like "ffmpeg version 9.1 Copyright ...", "n9.1" or "9.1-static" on some builds
	fields := strings.Fields(versionOutput)
	if len(fields) < 3 || fields[0] != "ffmpeg" || fields[1] != "version" {
		return errs.Errorf("unexpected ffmpeg -version output: %q", versionOutput)
	}
	var major, minor int
	if _, err := fmt.Sscanf(strings.TrimPrefix(fields[2], "n"), "%d.%d", &major, &minor); err != nil {
		return nil
	}
	if major < 9 || (major == 9 && minor < 1) {
		return errs.Errorf("ffmpeg %s is too old, potok requires ffmpeg 9.1 or newer", fields[2])
	}
	return nil
}

func Start(ctx context.Context, stream *Stream) error {
	log := log.With().Ctx(ctx).
		StructFields(stream).
		Str("httpMasterPlaylistPath", fmt.Sprintf("%s/%s/%s", HTTP_BASE_PATH, url.PathEscape(stream.Name), MASTER_PLAYLIST_NAME)).
		SubLogger()

	log.Info("Starting").
		Log()

	streamDir := config.Streaming.Dir.Join(stream.Name)
	err := streamDir.MakeAllDirs()
	if err != nil {
		return err
	}

	// the dvr is one more output of this ffmpeg, so it needs no second camera connection
	dvr := dvrDir(stream)
	if dvr != "" {
		err = dvr.MakeAllDirs()
		if err != nil {
			return err
		}
	}

	args, err := streamArgs(stream, []string{
		"-rtsp_transport", string(stream.RTSPTransport),
		"-timeout", fmt.Sprint(30_000000), // socket TCP I/O timeout in microseconds
		"-i", stream.URL,
	}, streamDir, dvr)
	if err != nil {
		return err
	}

	// truncated on every (re)start so it only holds the log of the running ffmpeg
	streamOut := streamDir.Join("stream.out")
	streamFile := streamDir.Join("stream.m3u8")

	log.Debug("ffmpeg").
		Str("args", strings.Join(args, " ")).
		Str("out", streamOut.AbsPath()).
		Str("stream", streamFile.AbsPath()).
		Log()

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	// dvr segment names and day dirs come from ffmpeg's strftime, which uses the process TZ
	cmd.Env = append(os.Environ(), "TZ="+dvrTZ)
	out, err := os.Create(streamOut.AbsPath())
	if err != nil {
		return err
	}
	defer out.Close()

	cmd.Stdout = out
	cmd.Stderr = out

	if err = cmd.Start(); err != nil {
		return err
	}
	// the stats page samples cpu and memory of the live ffmpeg by this pid
	ffmpegPIDs.Store(stream.Name, cmd.Process.Pid)

	go func() {
		err := cmd.Wait()
		ffmpegPIDs.Delete(stream.Name)
		if err != nil {
			log.Error("ffmpeg error").
				Err(err).
				Str("out", streamOut.AbsPath()).
				Log()
		} else {
			log.Info("ffmpeg done").
				Str("out", streamOut.AbsPath()).
				Log()
		}

		log.Info("Restarting after 3 seconds").
			Log()
		time.Sleep(time.Second * 3)

		err = Start(ctx, stream)
		if err != nil {
			log.Error("Restart error (will not restart again)").
				Err(err).
				Log()
		}
	}()

	return nil
}

// streamArgs returns the ffmpeg args that transcode the input args (everything up to and
// including -i) into hls and the optional snapshot inside streamDir, plus the dvr segments
// inside dvrDir when it's not empty. the input is passed in so tests can feed a generated
// source instead of a camera
func streamArgs(stream *Stream, input []string, streamDir, dvrDir fs.File) ([]string, error) {
	var args []string

	// keep stream.out small, ffmpeg would otherwise log progress stats forever
	args = append(args, "-nostats", "-loglevel", "warning")

	// restarts reuse the stream dir (snapshot.jpg and hls files survive), without -y ffmpeg
	// asks to overwrite on a closed stdin and exits, so the stream never comes back
	args = append(args, "-y")

	// input stream
	args = append(args, input...)

	// filters
	filterComplex := new(bytes.Buffer)
	{
		// watermarks
		{
			// inputs
			for _, watermark := range stream.Watermarks {
				if !watermark.File.Exists() {
					return nil, errs.Errorf("watermark file %q does not exist", watermark.File.Path())
				}
				args = append(args, "-i", watermark.File.Path())
			}

			// apply opacity to watermarks
			for i, watermark := range stream.Watermarks {
				filterComplex.WriteString(
					fmt.Sprintf("[%[1]d]lut=a=val*%.1f[%[1]dwm];",
						i+1, // +1 because stream is first input
						watermark.Opacity,
					),
				)
			}

			// apply watermarks to stream
			for i, watermark := range stream.Watermarks {
				var prevBg string
				if i == 0 {
					prevBg = "[0]"
				} else {
					prevBg = fmt.Sprintf("[bg%d]", i)
				}

				var bg string
				if i < len(stream.Watermarks)-1 {
					bg = fmt.Sprintf("[bg%d];", i+1)
				}

				filterComplex.WriteString(
					fmt.Sprintf("%[2]s[%[1]dwm]overlay=%[3]s%[4]s",
						i+1, // +1 because stream is first input
						prevBg,
						watermark.Position.FilterComplexWatermarkPosition(),
						bg,
					),
				)
			}
		}

		// scale
		{
			if stream.Scale != "" {
				if filterComplex.Len() > 0 {
					// if there's stuff in the filter complex, watermarks are applied - append the scale
					filterComplex.WriteString(",scale=" + stream.Scale)
				} else {
					// otherwise the scale is the only filter
					filterComplex.WriteString("scale=" + stream.Scale)
				}
			}
		}

		// snapshot
		{
			if stream.HasSnapshot() {
				// split the final video (watermarks and scale already applied) so the snapshot
				// reuses the same decode, one branch goes to hls and one is throttled to a frame per 30s
				if filterComplex.Len() > 0 {
					filterComplex.WriteString(",")
				} else {
					filterComplex.WriteString("[0:v]")
				}
				if dvrDir != "" {
					// the dvr only exists with a timelapse (which implies the snapshot), so it's a third
					// branch of the same split. 5 fps at 960 px is plenty for looking back and cheap to encode
					filterComplex.WriteString("split=3[hls][snapin][dvrin];[snapin]fps=1/30[snap];[dvrin]fps=5,scale=960:-2[dvr]")
				} else {
					filterComplex.WriteString("split=2[hls][snapin];[snapin]fps=1/30[snap]")
				}
			}
		}
	}

	if filterComplex.Len() > 0 {
		args = append(args, "-filter_complex", filterComplex.String())
	}

	// labeled filter outputs are not auto mapped, so pick the hls branch and keep the
	// camera audio (if any) the same way ffmpeg would pick it without maps
	if stream.HasSnapshot() {
		args = append(args, "-map", "[hls]", "-map", "0:a?")
	}

	// hls, program_date_time tags every segment with its wall clock time so players can
	// line the live edge up with the dvr playlist
	args = append(args,
		"-f", "hls",
		"-hls_time", "1",
		"-hls_flags", "delete_segments+omit_endlist+program_date_time",
		"-master_pl_name", MASTER_PLAYLIST_NAME,
	)

	// output, the x264 options below only apply to libx264 so it's picked explicitly
	args = append(args,
		"-c:v", "libx264",
		// recommendations from https://trac.ffmpeg.org/wiki/Encode/H.264
		// specifying the buffer and rate will make a bandwith entry in the master playlist for the #EXT-X-STREAM-INF
		"-crf", "23",
		"-maxrate", "2500k",
		"-bufsize", "5000k",
		"-preset", "superfast",
		"-tune", "fastdecode",
	)
	args = append(args, streamDir.Join("stream.m3u8").AbsPath())

	// second output, image2 keeps overwriting the same file and atomic_writing goes
	// through a .tmp + rename so readers never see a half written jpg
	if stream.HasSnapshot() {
		args = append(args,
			"-map", "[snap]",
			"-f", "image2",
			"-update", "1",
			"-atomic_writing", "1",
			"-q:v", "2",
			streamDir.Join(SNAPSHOT_NAME).AbsPath(),
		)
	}

	// third output, the dvr recording as 6s mpegts segments in a dir per day. a segment shows up
	// under its final name only once it's complete, because the name carries its duration (%%t,
	// in microseconds) which the dvr playlist uses as EXTINF. names are wall clock based so they
	// never collide across ffmpeg restarts and the old ones stay. the muxer's own playlist is
	// unused, the dvr playlist is built from the files on disk
	if dvrDir != "" && stream.HasSnapshot() {
		args = append(args,
			"-map", "[dvr]",
			"-c:v", "libx264",
			"-preset", "veryfast",
			// zerolatency drops the encoder lookahead, otherwise segments are opened (and named)
			// seconds after their frames were captured and the wall clock names drift from the content
			"-tune", "zerolatency",
			"-crf", "26",
			"-maxrate", "600k",
			"-bufsize", "1200k",
			// a keyframe every 2s at 5 fps, so seeking lands close and segments are exactly 6s
			"-g", "10",
			"-keyint_min", "10",
			"-sc_threshold", "0",
			"-f", "hls",
			"-hls_time", "6",
			"-hls_list_size", "1",
			"-hls_flags", "temp_file+second_level_segment_duration",
			"-strftime", "1",
			"-strftime_mkdir", "1",
			"-hls_segment_filename", dvrDir.Join("%Y-%m-%d", "%H-%M-%S_%%t.ts").AbsPath(),
			dvrDir.Join("recording.m3u8").AbsPath(),
		)
	}

	return args, nil
}
