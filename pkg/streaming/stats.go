package streaming

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"html/template"
	iofs "io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
	"github.com/ungerik/go-fs"
	"github.com/ungerik/go-httpx/httperr"
	"go.yaml.in/yaml/v3"
)

// STATS_TOKEN_ENV names the env var holding the token the stats routes require as ?token=,
// every stats route is a 404 while it's unset
const STATS_TOKEN_ENV = "POTOK_STATS_TOKEN"

const (
	// a stream whose playlist wasn't rewritten for this long counts as down, ffmpeg itself
	// can hang around for 30s on a dead camera because of -timeout
	statsLiveMaxAge = 10 * time.Second
	// cpu usage is measured over this window on every request
	statsCPUSample = 500 * time.Millisecond
	// disk used percent thresholds of the warning and critical status
	statsDiskWarning  = 80
	statsDiskCritical = 90
)

// pid of the running live ffmpeg per stream name, filled by Start so stats can sample it
var ffmpegPIDs sync.Map

//go:embed stats.html
var statsHTML string

var statsTemplate = template.Must(template.New("stats").Parse(statsHTML))

// Size is a byte count together with its human readable SI form, e.g. "1.2 GB".
type Size struct {
	Bytes uint64 `json:"bytes" yaml:"bytes"`
	Human string `json:"human" yaml:"human"`
}

func newSize(bytes uint64) Size {
	return Size{Bytes: bytes, Human: humanize.Bytes(bytes)}
}

// Stats is the body of the stats routes, the same keys are used for json and yaml.
type Stats struct {
	GeneratedAt time.Time     `json:"generated_at" yaml:"generated_at"`
	Disks       []StatsDisk   `json:"disks" yaml:"disks"`
	Usage       StatsUsage    `json:"usage" yaml:"usage"`
	CPU         StatsCPU      `json:"cpu" yaml:"cpu"`
	Memory      StatsMemory   `json:"memory" yaml:"memory"`
	FFmpeg      StatsFFmpeg   `json:"ffmpeg" yaml:"ffmpeg"`
	Streams     []StatsStream `json:"streams" yaml:"streams"`
}

// StatsDisk is one filesystem holding at least one of the configured dirs.
type StatsDisk struct {
	// Path is the mount point of the disk.
	Path string `json:"path" yaml:"path"`
	// Dirs lists the configured dirs (streaming, timelapse, dvr) that are on this disk.
	Dirs []StatsDiskDir `json:"dirs" yaml:"dirs"`
	// Status is ok, warning (80% used) or critical (90% used).
	Status      string  `json:"status" yaml:"status"`
	UsedPercent float64 `json:"used_percent" yaml:"used_percent"`
	Total       Size    `json:"total" yaml:"total"`
	Used        Size    `json:"used" yaml:"used"`
	Free        Size    `json:"free" yaml:"free"`
}

// StatsDiskDir is a configured dir, named by its config section.
type StatsDiskDir struct {
	Name string `json:"name" yaml:"name"`
	Path string `json:"path" yaml:"path"`
}

// StatsUsage is the space taken by each configured dir, a dir that is not configured is null.
type StatsUsage struct {
	Streams   *Size                `json:"streams" yaml:"streams"`
	DVR       *Size                `json:"dvr" yaml:"dvr"`
	Timelapse *StatsTimelapseUsage `json:"timelapse" yaml:"timelapse"`
}

type StatsTimelapseUsage struct {
	Total     Size `json:"total" yaml:"total"`
	Frames    Size `json:"frames" yaml:"frames"`
	Videos    Size `json:"videos" yaml:"videos"`
	Snapshots Size `json:"snapshots" yaml:"snapshots"`
}

type StatsCPU struct {
	// Percent is the usage of all cores together, 0 to 100.
	Percent float64 `json:"percent" yaml:"percent"`
	Cores   int     `json:"cores" yaml:"cores"`
	// Load is the 1, 5 and 15 minute load average.
	Load []float64 `json:"load" yaml:"load"`
}

type StatsMemory struct {
	Percent float64 `json:"percent" yaml:"percent"`
	Total   Size    `json:"total" yaml:"total"`
	Used    Size    `json:"used" yaml:"used"`
}

// StatsFFmpeg sums up every ffmpeg started by this server, the live ones and the timelapse film builds.
type StatsFFmpeg struct {
	// CPUPercent is relative to a single core, like top, so it goes above 100 on multiple cores.
	CPUPercent float64 `json:"cpu_percent" yaml:"cpu_percent"`
	Memory     Size    `json:"memory" yaml:"memory"`
	Processes  int     `json:"processes" yaml:"processes"`
}

type StatsStream struct {
	Name string `json:"name" yaml:"name"`
	// Live is true when the live playlist was rewritten within the last 10 seconds.
	Live bool `json:"live" yaml:"live"`
	// LastUpdateSeconds is the age of the live playlist, null when there is none yet.
	LastUpdateSeconds *int64 `json:"last_update_seconds" yaml:"last_update_seconds"`
	// DVRRecording is true when the stream is live inside the dvr hours window.
	DVRRecording bool `json:"dvr_recording" yaml:"dvr_recording"`
	// FFmpeg is the live ffmpeg of the stream, null while it is restarting.
	FFmpeg *StatsProcess `json:"ffmpeg" yaml:"ffmpeg"`
	// Links are the urls served for the stream, depending on its config.
	Links []StatsLink `json:"links" yaml:"links"`
	// Timelapses are the finished films of the stream, oldest first, null without a timelapse.
	Timelapses []StatsTimelapse `json:"timelapses" yaml:"timelapses"`
}

// StatsTimelapse is a finished timelapse film. Its url is absolute in json and yaml and relative to the server root in html.
type StatsTimelapse struct {
	Date string `json:"date" yaml:"date"`
	URL  string `json:"url" yaml:"url"`
}

// StatsLink is a url served for a stream. It is absolute in json and yaml and relative to the server root in html.
type StatsLink struct {
	Name string `json:"name" yaml:"name"`
	URL  string `json:"url" yaml:"url"`
}

type StatsProcess struct {
	PID        int32   `json:"pid" yaml:"pid"`
	CPUPercent float64 `json:"cpu_percent" yaml:"cpu_percent"`
	Memory     Size    `json:"memory" yaml:"memory"`
}

// StatsHandler serves /stats, /stats.html, /stats.json, /stats.yaml and /stats.yml,
// all of them only with ?token= matching the POTOK_STATS_TOKEN env var.
func StatsHandler(res http.ResponseWriter, req *http.Request) {
	// a wrong token looks exactly like a route that doesn't exist
	token := os.Getenv(STATS_TOKEN_ENV)
	if token == "" || subtle.ConstantTimeCompare([]byte(req.URL.Query().Get("token")), []byte(token)) != 1 {
		httperr.NotFound.ServeHTTP(res, req)
		return
	}

	stats := collectStats(time.Now())

	res.Header().Set("Cache-Control", "no-store")
	ext := path.Ext(req.URL.Path)
	// json and yaml are read outside a browser, so their urls carry the scheme and host the stats
	// were requested on. the html page keeps them relative to whatever host it was opened on
	if ext == ".json" || ext == ".yaml" || ext == ".yml" {
		base := "http://" + req.Host
		if req.TLS != nil {
			base = "https://" + req.Host
		}
		for i := range stats.Streams {
			for j := range stats.Streams[i].Links {
				stats.Streams[i].Links[j].URL = base + stats.Streams[i].Links[j].URL
			}
			for j := range stats.Streams[i].Timelapses {
				stats.Streams[i].Timelapses[j].URL = base + stats.Streams[i].Timelapses[j].URL
			}
		}
	}
	var err error
	switch ext {
	case ".json":
		res.Header().Set("content-type", "application/json")
		enc := json.NewEncoder(res)
		enc.SetIndent("", "  ")
		err = enc.Encode(stats)
	case ".yaml", ".yml":
		res.Header().Set("content-type", "application/yaml")
		err = yaml.NewEncoder(res).Encode(stats)
	default:
		res.Header().Set("content-type", "text/html; charset=utf-8")
		err = statsTemplate.Execute(res, stats)
	}
	if err != nil {
		log.Error("Writing stats").Err(err).Log()
	}
}

// collectStats gathers everything on the stats page, it blocks for the cpu sample window.
func collectStats(now time.Time) *Stats {
	stats := &Stats{GeneratedAt: now.UTC(), Disks: []StatsDisk{}, Streams: []StatsStream{}}

	// disks, deduped by device so a single disk holding every dir shows up once
	dirs := []struct {
		name string
		dir  fs.File
	}{
		{"streaming", config.Streaming.Dir},
		{"timelapse", config.Timelapse.Dir},
		{"dvr", config.DVR.Dir},
	}
	diskIndex := map[uint64]int{}
	for _, d := range dirs {
		if d.dir == "" {
			continue
		}
		info, err := os.Stat(d.dir.AbsPath())
		if err != nil {
			continue
		}
		// Dev is int32 on darwin and uint64 on linux
		dev := uint64(info.Sys().(*syscall.Stat_t).Dev)
		if i, ok := diskIndex[dev]; ok {
			stats.Disks[i].Dirs = append(stats.Disks[i].Dirs, StatsDiskDir{d.name, d.dir.AbsPath()})
			continue
		}
		// the mount point is the topmost parent still on the same device, so the disk isn't
		// labeled with whichever configured dir happened to be found first
		mount := d.dir.AbsPath()
		for mount != "/" {
			parent, err := os.Stat(filepath.Dir(mount))
			if err != nil || uint64(parent.Sys().(*syscall.Stat_t).Dev) != dev {
				break
			}
			mount = filepath.Dir(mount)
		}
		usage, err := disk.Usage(d.dir.AbsPath())
		if err != nil {
			log.Error("Reading disk usage").Str("path", d.dir.AbsPath()).Err(err).Log()
			continue
		}
		status := "ok"
		if usage.UsedPercent >= statsDiskCritical {
			status = "critical"
		} else if usage.UsedPercent >= statsDiskWarning {
			status = "warning"
		}
		diskIndex[dev] = len(stats.Disks)
		stats.Disks = append(stats.Disks, StatsDisk{
			Path:        mount,
			Dirs:        []StatsDiskDir{{d.name, d.dir.AbsPath()}},
			Status:      status,
			UsedPercent: usage.UsedPercent,
			Total:       newSize(usage.Total),
			Used:        newSize(usage.Used),
			Free:        newSize(usage.Free),
		})
	}

	// dir sizes are walked on every request, the trees only hold a few thousand files
	if config.Streaming.Dir != "" {
		size := newSize(dirSize(config.Streaming.Dir))
		stats.Usage.Streams = &size
	}
	if config.DVR.Dir != "" {
		size := newSize(dirSize(config.DVR.Dir))
		stats.Usage.DVR = &size
	}
	if config.Timelapse.Dir != "" {
		frames := dirSize(config.Timelapse.Dir.Join("frames"))
		videos := dirSize(config.Timelapse.Dir.Join("videos"))
		snapshots := dirSize(config.Timelapse.Dir.Join("snapshots"))
		stats.Usage.Timelapse = &StatsTimelapseUsage{
			Total:     newSize(dirSize(config.Timelapse.Dir)),
			Frames:    newSize(frames),
			Videos:    newSize(videos),
			Snapshots: newSize(snapshots),
		}
	}

	// every ffmpeg is a direct child, the live ones and the film builds (nice execs into ffmpeg)
	var ffmpegs []*process.Process
	if self, err := process.NewProcess(int32(os.Getpid())); err == nil {
		children, _ := self.Children()
		for _, child := range children {
			if name, _ := child.Name(); name == "ffmpeg" {
				ffmpegs = append(ffmpegs, child)
			}
		}
	}

	// process cpu is the cpu time spent during the system cpu sample, so both cover the same window
	before := map[int32]float64{}
	for _, p := range ffmpegs {
		if times, err := p.Times(); err == nil {
			before[p.Pid] = times.User + times.System
		}
	}
	if percents, err := cpu.Percent(statsCPUSample, false); err == nil && len(percents) > 0 {
		stats.CPU.Percent = percents[0]
	}
	procs := map[int32]*StatsProcess{}
	var ffmpegMemory uint64
	for _, p := range ffmpegs {
		start, ok := before[p.Pid]
		times, err := p.Times()
		if !ok || err != nil {
			continue
		}
		proc := &StatsProcess{PID: p.Pid, CPUPercent: (times.User + times.System - start) / statsCPUSample.Seconds() * 100}
		if memory, err := p.MemoryInfo(); err == nil {
			proc.Memory = newSize(memory.RSS)
		}
		procs[p.Pid] = proc
		stats.FFmpeg.CPUPercent += proc.CPUPercent
		ffmpegMemory += proc.Memory.Bytes
	}
	stats.FFmpeg.Memory = newSize(ffmpegMemory)
	stats.FFmpeg.Processes = len(procs)

	stats.CPU.Cores, _ = cpu.Counts(true)
	stats.CPU.Load = []float64{}
	if avg, err := load.Avg(); err == nil {
		stats.CPU.Load = []float64{avg.Load1, avg.Load5, avg.Load15}
	}
	if memory, err := mem.VirtualMemory(); err == nil {
		stats.Memory = StatsMemory{Percent: memory.UsedPercent, Total: newSize(memory.Total), Used: newSize(memory.Used)}
	}

	for _, stream := range config.Streams {
		s := StatsStream{Name: stream.Name}
		if info, err := os.Stat(config.Streaming.Dir.Join(stream.Name, "stream.m3u8").AbsPath()); err == nil {
			age := now.Sub(info.ModTime())
			seconds := int64(age.Seconds())
			s.LastUpdateSeconds = &seconds
			s.Live = age < statsLiveMaxAge
		}
		s.DVRRecording = s.Live && dvrDir(stream) != "" && stream.Timelapse.InWindow(now.In(timelapseLocation))
		if pid, ok := ffmpegPIDs.Load(stream.Name); ok {
			s.FFmpeg = procs[int32(pid.(int))]
		}
		// every route that serves something for this stream, escaped because names have spaces.
		// snapshots sit together, and the timelapse index goes last so the html can hang the films below it
		name := url.PathEscape(stream.Name)
		s.Links = []StatsLink{{"Live playlist", HTTP_BASE_PATH + "/" + name + "/" + MASTER_PLAYLIST_NAME}}
		if stream.HasSnapshot() {
			s.Links = append(s.Links, StatsLink{"Snapshot", HTTP_BASE_PATH + "/" + name + "/" + SNAPSHOT_NAME})
		}
		if stream.Timelapse != nil {
			s.Links = append(s.Links, StatsLink{"Daily snapshot", TIMELAPSE_HTTP_BASE_PATH + "/" + name + "/" + now.In(timelapseLocation).Format(dateLayout) + ".jpg"})
		}
		if dvrDir(stream) != "" {
			s.Links = append(s.Links, StatsLink{"DVR playlist", HTTP_BASE_PATH + "/" + name + "/dvr.m3u8"})
		}
		if stream.Timelapse != nil {
			s.Links = append(s.Links, StatsLink{"Timelapse index", TIMELAPSE_HTTP_BASE_PATH + "/" + name + "/" + TIMELAPSE_INDEX_NAME})
		}
		// same dates as the timelapse index.json, linked to their films
		if stream.Timelapse != nil {
			dates, err := timelapseDates(stream.Name)
			if err != nil {
				log.Error("Listing timelapse films").Str("stream", stream.Name).Err(err).Log()
			}
			s.Timelapses = []StatsTimelapse{}
			for _, date := range dates {
				s.Timelapses = append(s.Timelapses, StatsTimelapse{date, TIMELAPSE_HTTP_BASE_PATH + "/" + name + "/" + date + ".mp4"})
			}
		}
		stats.Streams = append(stats.Streams, s)
	}

	return stats
}

// dirSize sums the sizes of all files below dir, 0 when it doesn't exist.
// files vanishing during the walk (pruned segments) are skipped
func dirSize(dir fs.File) (size uint64) {
	_ = filepath.WalkDir(dir.AbsPath(), func(_ string, entry iofs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			size += uint64(info.Size())
		}
		return nil
	})
	return size
}
