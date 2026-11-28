<div align="center">
  <br />

![potok](logo.png)

  <p>Video transcoding solution converting live webcam streams to HLS (<a href="https://developer.apple.com/streaming">HTTP Live Streaming</a>) that browsers and players can consume. It also supports often needed requirements like watermarking and scaling the video streams.</p>
</div>

## Requirements

- [Go](https://go.dev/) 1.27 or newer (for development only)
- [ffmpeg](https://www.ffmpeg.org/) 9.1 or newer, built with libx264 (the server refuses to start with an older version, git master builds reporting `ffmpeg version N-...` are accepted)
  - Install latest release for macOS
    ```sh
    brew install ffmpeg
    ```
  - Install a static build for Linux (glibc >= 2.28), the GPL variant includes libx264
    ```sh
    wget https://github.com/BtbN/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-linux64-gpl.tar.xz
    tar xvf ffmpeg-master-latest-linux64-gpl.tar.xz
    sudo mv ffmpeg-master-latest-linux64-gpl/bin/ff* /usr/local/bin/
    ```
  - Check the installed version
    ```sh
    ffmpeg -version
    ```

## Defining Streams

Streams are defined in a single YAML file following the format:

```yaml
- name: <Stream Name> (required)
  url: <URL of the IP camera> (required)
  rtsp_transport: <"tcp" or "udp"> (optional, "tcp" is default)
  scale: <width:height> (optional)
  watermarks:
    - file: <path to the image> (required)
      opacity: <0.1 - 1> (required)
      position: <"top-left" or "center" or "bottom-right"> (required)
  snapshot: <true or false> (optional, false is default)
  timelapse: (optional, implies snapshot)
    hours: <HH:MM-HH:MM capture window in Europe/Sarajevo time> (required)
```

Example:

```yaml
- name: My Camera
  url: rtsp://user:password@192.168.1.10:554/stream
  scale: 1920:-2
  snapshot: true
  timelapse:
    hours: "07:00-22:00"
```

Definitions will be transcoded and the main streaming playlist (video) will each be served over HTTP at:

```
http://localhost:53030/streaming/<Stream Name>/playlist.m3u8
```

## Snapshot

With `snapshot: true` the same ffmpeg process also writes a JPEG of the final video (watermarks and scale applied) every 30 seconds. It is served with `Cache-Control: no-cache` at:

```
http://localhost:53030/streaming/<Stream Name>/snapshot.jpg
```

If the camera goes down, the last snapshot stays available.

## Timelapse

With `timelapse` configured, the snapshot is copied once a minute while the current Europe/Sarajevo time is inside `hours`. Snapshots older than 45 seconds (camera down) are skipped. Frames are stored at `TIMELAPSE_DIR/frames/<Stream Name>/YYYY-MM-DD/HH-MM-SS.jpg`.

Once an hour (and on server start) a film is built for every day whose window is over and that has no film yet: 25 fps, 1920 px wide, H.264, written to `TIMELAPSE_DIR/videos/<Stream Name>/YYYY-MM-DD.mp4`. Days with fewer than 25 frames get no film. Films are built with `nice -n 19`, one at a time.

The same hourly job applies retention to everything found on disk (also cameras no longer in the YAML file):

- frame days older than `TIMELAPSE_KEEP_FRAMES` are deleted
- films older than `TIMELAPSE_KEEP_VIDEOS` are deleted
- while the films take more than `TIMELAPSE_MAX_SIZE` or the disk holding `TIMELAPSE_DIR` has less than `TIMELAPSE_MIN_FREE` free, the oldest film across all cameras is deleted

Films and a JSON array of available dates (ascending, e.g. `["2025-01-14","2025-01-15"]`) are served for streams with a timelapse at:

```
http://localhost:53030/timelapse/<Stream Name>/index.json
http://localhost:53030/timelapse/<Stream Name>/YYYY-MM-DD.mp4
```

## Environment Variables

| Variable | Description |
| --- | --- |
| `STREAMING_STREAMS_FILE` | Path to the streams YAML file (required) |
| `STREAMING_DIR` | Directory for the HLS files and snapshots (required) |
| `STREAMING_DELETE_CONTENTS_ON_START` | Delete each stream directory's contents once on server start (`true`/`false`) |
| `TIMELAPSE_DIR` | Directory for timelapse frames and films (required if any stream has a timelapse) |
| `TIMELAPSE_KEEP_FRAMES` | How long frame days are kept, Go duration (default `48h`) |
| `TIMELAPSE_KEEP_VIDEOS` | How long films are kept, Go duration (default `9600h`, 400 days) |
| `TIMELAPSE_MAX_SIZE` | Maximum total size of all films in GB (default `50`) |
| `TIMELAPSE_MIN_FREE` | Minimum free disk space in GB on the disk of `TIMELAPSE_DIR` (default `10`) |

## Development

[mise](https://mise.jdx.dev/) installs the ffmpeg version pinned in `mise.toml` (9.1.0, with libx264 and ffprobe). Run the checks through `mise x` so the tests use it:

```sh
mise i
mise x -- go build ./...
mise x -- go vet ./...
mise x -- go test ./...
```

The tests in `pkg/streaming/ffmpeg_test.go` run the real `ffmpeg` and `ffprobe` binaries against generated video, so the live stream arguments and the timelapse film build are checked end to end. They are skipped when `ffmpeg` or `ffprobe` is not on `PATH`.

## Web Player

Since only Apple products natively support HLS, you're recommended to use [HLS.js](https://github.com/video-dev/hls.js) as an open-source browser player.

## Meaning of "potok"

The literal transalation of "stream" in Bosnian/Croatian/Serbian language is "potok" ([Google Translate](https://translate.google.com/?sl=en&tl=bs&text=stream&op=translate)). It is actually a river stream.
