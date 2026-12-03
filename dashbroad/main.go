// rip-dashboard: a small web dashboard for the autorip/encode scripts.
//
// It reads rip/events.jsonl (written by autorip.sh and encode.sh), the watch
// folder (the encode queue) and the log folder, and never changes them.
//
// Optional extras:
//   - EJECT=1: an Eject button per drive (needs /dev and the cdrom group).
//   - STATE_DIR: a small writable folder where the "Clear" buttons keep
//     state.json (when Finished / Problems were last cleared).
//   - KEEP_DAYS: hide finished and failed jobs older than this many days.
//   - names.json (also in STATE_DIR): real names typed in for discs with
//     names like "7000077244_1". encode.sh reads it too, so a name set
//     before the encode starts is also used for the file name.
//
// KyberForge (optional, off by default): set KYBERFORGE_TOKEN and point
// KyberForge's "External Dashboard Push" at this dashboard. KyberForge then
// POSTs its queue to /api/kyberforge/ingest and its waiting / encoding /
// finished / failed jobs are merged into this page (see kyberforge.go).
//
// Encode progress comes from ffmpeg's own -progress output, which encode.sh
// writes to rip/encode/.ffmpeg-progress (plus the movie length in seconds in
// rip/encode/.ffmpeg-duration). Without those files the page just shows
// "encoding" as before.
package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // so TZ works in a minimal container with no zoneinfo
)

//go:embed templates/*.html
var templateFS embed.FS

// Every setting can be a flag or an environment variable (handy in Docker).
// A flag wins over the environment variable.
var (
	listen    = flag.String("listen", env("LISTEN", ":8085"), "address to listen on [env LISTEN]")
	ripRoot   = flag.String("rip-root", env("RIP_ROOT", "/home/mike/rip"), "rip root folder (has events.jsonl, watch/) [env RIP_ROOT]")
	logDir    = flag.String("log-dir", env("LOG_DIR", "/var/log/encode-rip-logs"), "folder with the rip and encode logs; only autorip_*.log and encode.log are shown [env LOG_DIR]")
	stateDir  = flag.String("state-dir", env("STATE_DIR", ""), "writable folder for state.json (Clear buttons); empty = no Clear buttons [env STATE_DIR]")
	keepDays  = flag.Int("keep-days", envInt("KEEP_DAYS", 0), "hide finished/failed jobs older than N days, 0 = keep all [env KEEP_DAYS]")
	ejectOn   = flag.Bool("eject", env("EJECT", "") == "1" || env("EJECT", "") == "true", "show Eject buttons; needs /dev/srN and the cdrom group [env EJECT=1]")
	drivesF   = flag.String("drives", env("DRIVES", ""), "drives to always show, e.g. sr0,sr1 (default: whatever /dev/sr* exists) [env DRIVES]")
	refreshS  = flag.Int("refresh", envInt("REFRESH", 15), "dashboard auto-refresh in seconds, 0 = off [env REFRESH]")
	maxEvents = flag.Int("max-events", envInt("MAX_EVENTS", 5000), "only the newest N events are read [env MAX_EVENTS]")
)

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(env(key, "")); err == nil {
		return n
	}
	return def
}

const (
	defaultLines = 500
	maxLogBytes  = 4 << 20 // never send more than the last 4 MB of a log
	listLimit    = 50
)

// ---------- Data ----------

type Event struct {
	TS      string    `json:"ts"`
	Stage   string    `json:"stage"`  // rip | encode | move | drive
	Status  string    `json:"status"` // started | done | failed
	Drive   string    `json:"drive"`
	Title   string    `json:"title"`
	File    string    `json:"file"`
	Message string    `json:"message"`
	Log     string    `json:"log"`
	Source  string    `json:"source"` // encode events: the watch/ file it came from
	Time    time.Time `json:"time"`
	Key     string    `json:"key,omitempty"`  // which rip this is, for names.json
	Name    string    `json:"name,omitempty"` // real name typed in on the dashboard
}

type Drive struct {
	Name   string `json:"name"`
	Busy   bool   `json:"busy"`
	Failed bool   `json:"failed"` // last rip failed and Problems wasn't cleared since
	Last   *Event `json:"last,omitempty"`
	Eject  *Event `json:"eject,omitempty"` // result of the last Eject press (kept in memory)
}

type QueueItem struct {
	Title string    `json:"title"`
	File  string    `json:"file"`
	Added time.Time `json:"added"`
	Size  int64     `json:"size"`
	Key   string    `json:"key"`
	Name  string    `json:"name,omitempty"`
}

type Status struct {
	Now         time.Time   `json:"now"`
	CanEject    bool        `json:"can_eject"`
	CanClear    bool        `json:"can_clear"`
	ShowAll     bool        `json:"show_all"`
	Hidden      int         `json:"hidden"` // finished + failed jobs hidden by Clear / KEEP_DAYS
	Drives      []Drive     `json:"drives"`
	Encoding    *Event      `json:"encoding,omitempty"`
	Progress    *Progress   `json:"progress,omitempty"`
	Queue       []QueueItem `json:"queue"`
	Completed   []Event     `json:"completed"`
	Failures    []Event     `json:"failures"`
	FailedFiles []QueueItem `json:"failed_files"`
	Warning     string      `json:"warning,omitempty"`
	KyberForge  *KFView     `json:"kyberforge,omitempty"` // KyberForge: pushed state (nil when not used)
}

// readEvents returns the newest *maxEvents events, oldest first.
func readEvents(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var events []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue // skip a half-written or broken line
		}
		e.Time, _ = time.Parse(time.RFC3339, e.TS)
		events = append(events, e)
		if len(events) > 2**maxEvents {
			events = append([]Event(nil), events[len(events)-*maxEvents:]...)
		}
	}
	if len(events) > *maxEvents {
		events = events[len(events)-*maxEvents:]
	}
	return events, sc.Err()
}

func buildStatus(showAll bool) Status {
	st := Status{Now: time.Now(), CanEject: *ejectOn, CanClear: *stateDir != "", ShowAll: showAll,
		Queue: []QueueItem{}, Completed: []Event{}, Failures: []Event{}, FailedFiles: []QueueItem{}}

	// Anything at or before these times is hidden (unless showAll).
	cs := loadState()
	finCut, probCut := cs.FinishedCleared, cs.ProblemsCleared
	if *keepDays > 0 {
		age := time.Now().AddDate(0, 0, -*keepDays)
		finCut, probCut = later(finCut, age), later(probCut, age)
	}
	if showAll {
		finCut, probCut = time.Time{}, time.Time{}
	}

	events, err := readEvents(filepath.Join(*ripRoot, "events.jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			st.Warning = "No events yet. events.jsonl appears after the first disc is ripped."
		} else {
			st.Warning = "Could not read events.jsonl: " + err.Error()
		}
	}

	drives := map[string]*Drive{}
	getDrive := func(n string) *Drive {
		d := drives[n]
		if d == nil {
			d = &Drive{Name: n}
			drives[n] = d
		}
		return d
	}
	// Drives that exist on this machine show up even before their first rip.
	// (Inside Docker there is no /dev/sr*, so set DRIVES instead.)
	if *drivesF != "" {
		for _, n := range strings.Split(*drivesF, ",") {
			if n = strings.TrimPrefix(strings.TrimSpace(n), "/dev/"); n != "" {
				getDrive(n)
			}
		}
	} else if devs, _ := filepath.Glob("/dev/sr[0-9]*"); devs != nil {
		for _, d := range devs {
			getDrive(filepath.Base(d))
		}
	}

	names := loadNames()
	for i := range events {
		e := events[i]
		e.Key = eventKey(e)
		e.Name = names[e.Key]
		switch e.Stage {
		case "rip":
			if e.Drive == "" {
				continue
			}
			d := getDrive(e.Drive)
			d.Last = &e
			d.Busy = e.Status == "started"
			d.Failed = e.Status == "failed" && e.Time.After(probCut)
		case "encode", "move":
			switch e.Status {
			case "started":
				if e.Stage != "encode" {
					break
				}
				st.Encoding = &e // a newer start replaces one that never finished (service restart)
			case "done", "failed":
				if st.Encoding != nil && st.Encoding.Title == e.Title {
					st.Encoding = nil
				}
			}
			if e.Stage == "encode" && e.Status == "done" {
				if e.Time.After(finCut) {
					st.Completed = append(st.Completed, e)
				} else {
					st.Hidden++
				}
			}
		}
		if e.Status == "failed" {
			if e.Time.After(probCut) {
				st.Failures = append(st.Failures, e)
			} else {
				st.Hidden++
			}
		}
	}

	ejectMu.Lock()
	for n, r := range ejectResults {
		if time.Since(r.Time) < 15*time.Minute {
			r := r
			getDrive(n).Eject = &r
		}
	}
	ejectMu.Unlock()

	for _, d := range drives {
		st.Drives = append(st.Drives, *d)
	}
	sort.Slice(st.Drives, func(i, j int) bool { return st.Drives[i].Name < st.Drives[j].Name })

	st.Completed = newestFirst(st.Completed, listLimit)
	st.Failures = newestFirst(st.Failures, 20)

	// Encode queue: finished rips waiting in watch/. The file being encoded
	// stays there until it's done, so leave it out.
	st.Queue = scanMKVs(filepath.Join(*ripRoot, "watch"), names)
	if st.Encoding != nil {
		for i, q := range st.Queue {
			if q.Key == st.Encoding.Key || (st.Encoding.Source == "" && q.Title == st.Encoding.Title) {
				st.Queue = append(st.Queue[:i], st.Queue[i+1:]...)
				break
			}
		}
	}
	st.FailedFiles = scanMKVs(filepath.Join(*ripRoot, "watch", "failed"), names)
	if st.Encoding != nil {
		st.Progress = readProgress(st.Encoding.Time)
	}
	mergeKyberForge(&st, names, finCut, probCut) // KyberForge: add pushed jobs (no-op when not used)
	return st
}

// ---------- Encode progress ----------

// stallAfter: no progress update for this long means ffmpeg is stuck or gone.
// encode.sh runs ffmpeg with -stats_period 10, so this is 12 missed updates.
const stallAfter = 2 * time.Minute

type Progress struct {
	Percent  float64   `json:"percent"`    // 0-100, -1 if the movie length is unknown
	OutTime  float64   `json:"out_time_s"` // seconds of the movie encoded so far
	Duration float64   `json:"duration_s"` // movie length in seconds, 0 if unknown
	Speed    float64   `json:"speed"`      // 0.5 = encoding at half real time
	FPS      float64   `json:"fps"`
	OutSize  int64     `json:"out_size"` // bytes written so far
	EstSize  int64     `json:"est_size"` // guessed final size, 0 if unknown
	ETA      float64   `json:"eta_s"`    // seconds left, -1 if unknown
	Updated  time.Time `json:"updated"`  // last time ffmpeg wrote progress
	Stalled  bool      `json:"stalled"`  // no update for stallAfter
	Ending   bool      `json:"ending"`   // ffmpeg said progress=end
}

// readProgress parses the last complete block of ffmpeg's -progress file.
// It ignores a file older than the current encode (left over from the last one).
func readProgress(started time.Time) *Progress {
	path := filepath.Join(*ripRoot, "encode", ".ffmpeg-progress")
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || (!started.IsZero() && fi.ModTime().Before(started.Add(-time.Minute))) {
		return nil
	}
	const tail = 8 << 10
	if fi.Size() > tail {
		f.Seek(fi.Size()-tail, io.SeekStart)
	}
	b, _ := io.ReadAll(io.LimitReader(f, tail))

	// A block ends with a progress=continue|end line; use the last full one.
	text := string(b)
	end := strings.LastIndex(text, "progress=")
	if end < 0 {
		return nil
	}
	if nl := strings.IndexByte(text[end:], '\n'); nl >= 0 {
		text = text[:end+nl]
	}
	if start := strings.LastIndex(text[:end], "progress="); start >= 0 {
		text = text[start:] // drop older blocks
	}
	kv := map[string]string{}
	for _, l := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			kv[k] = v
		}
	}

	p := &Progress{Percent: -1, ETA: -1, Updated: fi.ModTime()}
	if us, err := strconv.ParseFloat(kv["out_time_us"], 64); err == nil && us > 0 {
		p.OutTime = us / 1e6
	}
	p.Speed, _ = strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(kv["speed"]), "x"), 64)
	p.FPS, _ = strconv.ParseFloat(kv["fps"], 64)
	p.OutSize, _ = strconv.ParseInt(kv["total_size"], 10, 64)
	p.Ending = kv["progress"] == "end"
	p.Stalled = !p.Ending && time.Since(p.Updated) > stallAfter

	if b, err := os.ReadFile(filepath.Join(*ripRoot, "encode", ".ffmpeg-duration")); err == nil {
		p.Duration, _ = strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	}
	if p.Duration > 0 {
		p.Percent = math.Min(100, p.OutTime/p.Duration*100)
		if p.Speed > 0 {
			// ffmpeg's speed is the average since the start, so this is steady.
			p.ETA = math.Max(0, (p.Duration-p.OutTime)/p.Speed)
		}
		if p.Percent >= 5 && p.OutSize > 0 { // early on the encoder is still buffering
			p.EstSize = int64(float64(p.OutSize) * 100 / p.Percent)
		}
	}
	return p
}

// hm formats seconds as "10h 25m", "25m" or "under a minute".
func hm(sec float64) string {
	if sec < 60 {
		return "under a minute"
	}
	m := int(sec / 60)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %02dm", m/60, m%60)
}

func newestFirst(in []Event, limit int) []Event {
	out := make([]Event, 0, len(in))
	for i := len(in) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, in[i])
	}
	return out
}

// scanMKVs lists *.mkv in dir, oldest first, using the .json sidecar for the title.
func scanMKVs(dir string, names map[string]string) []QueueItem {
	items := []QueueItem{}
	files, _ := filepath.Glob(filepath.Join(dir, "*.mkv"))
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		name := filepath.Base(f)
		title := strings.ReplaceAll(jobStamp.ReplaceAllString(strings.TrimSuffix(name, ".mkv"), ""), "_", " ")
		if b, err := os.ReadFile(strings.TrimSuffix(f, ".mkv") + ".json"); err == nil {
			var meta struct {
				Title string `json:"title"`
			}
			if json.Unmarshal(b, &meta) == nil && meta.Title != "" {
				title = meta.Title
			}
		}
		key := strings.TrimSuffix(name, ".mkv")
		items = append(items, QueueItem{Title: title, File: name, Added: fi.ModTime(), Size: fi.Size(), Key: key, Name: names[key]})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Added.Before(items[j].Added) })
	return items
}

// ---------- Eject ----------

var (
	driveName    = regexp.MustCompile(`^sr[0-9]{1,2}$`)
	ejectMu      sync.Mutex
	ejectResults = map[string]Event{} // last result per drive, shown on the card for 15 min
)

const (
	cdromEject    = 0x5309 // CDROMEJECT
	cdromLockDoor = 0x5329 // CDROM_LOCKDOOR
)

// ejectDrive does what `eject /dev/srN` does: unlock the tray, then open it.
func ejectDrive(name string) error {
	// O_NONBLOCK so open works with no disc / tray open.
	f, err := os.OpenFile("/dev/"+name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fd := f.Fd()
	syscall.Syscall(syscall.SYS_IOCTL, fd, cdromLockDoor, 0) // best effort
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, cdromEject, 0); e != 0 {
		return e
	}
	return nil
}

func ejectMessage(err error) (status, msg string) {
	switch {
	case err == nil:
		return "done", "Ejected"
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.ENODEV), errors.Is(err, syscall.ENOMEDIUM):
		return "failed", "Eject failed: drive not connected"
	case errors.Is(err, syscall.EBUSY):
		return "failed", "Eject failed: drive is busy (rip still running?)"
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EPERM):
		return "failed", "Eject failed: no permission (cdrom group / device rule)"
	default:
		return "failed", "Eject failed: " + err.Error()
	}
}

// sameOrigin rejects cross-site form posts (another web page making your
// browser press a button).
func sameOrigin(r *http.Request) bool {
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

// postOnly checks method and origin; false means an error was already sent.
func postOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return false
	}
	if !sameOrigin(r) {
		http.Error(w, "Cross-site request refused", http.StatusForbidden)
		return false
	}
	return true
}

func handleEject(w http.ResponseWriter, r *http.Request) {
	if !*ejectOn {
		http.Error(w, "Eject is off (set EJECT=1)", http.StatusNotFound)
		return
	}
	if !postOnly(w, r) {
		return
	}
	drive := r.FormValue("drive")
	if !driveName.MatchString(drive) {
		http.Error(w, "Bad drive name", http.StatusBadRequest)
		return
	}
	err := ejectDrive(drive)
	status, msg := ejectMessage(err)
	log.Printf("eject %s from %s: %s (%v)", drive, r.RemoteAddr, msg, err)
	now := time.Now()
	ejectMu.Lock()
	ejectResults[drive] = Event{TS: now.Format(time.RFC3339), Stage: "eject", Status: status, Drive: drive, Message: msg, Time: now}
	ejectMu.Unlock()
	if r.FormValue("json") == "1" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"drive": drive, "status": status, "message": msg})
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- Clear (state.json) ----------

type clearState struct {
	FinishedCleared time.Time `json:"finished_cleared"`
	ProblemsCleared time.Time `json:"problems_cleared"`
}

var stateMu sync.Mutex

func statePath() string { return filepath.Join(*stateDir, "state.json") }

func loadState() clearState {
	var cs clearState
	if *stateDir == "" {
		return cs
	}
	if b, err := os.ReadFile(statePath()); err == nil {
		json.Unmarshal(b, &cs)
	}
	return cs
}

// saveState writes atomically so a crash can't leave half a file.
func saveState(cs clearState) error {
	b, _ := json.MarshalIndent(cs, "", "  ")
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, statePath())
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ---------- Real names (names.json) ----------

// names.json maps a rip's key (the watch/ file name without .mkv, e.g.
// 7000077244_1_20261119_021405) to the real name. Flat on purpose, so
// encode.sh can read it with: jq -r --arg k "$name" '.[$k] // empty'

var (
	nameKey    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,200}$`)
	mediaExt   = regexp.MustCompile(`\.(mkv|mp4|m4v)$`)
	badNameRun = regexp.MustCompile(`[\x00-\x1f/\\]+`)
)

// eventKey says which rip an event belongs to. Encode events written by the
// new encode.sh carry the source file; rip events and encode failures have
// it in File. Older encode events only have the output name, which still
// works as a key for a note.
func eventKey(e Event) string {
	f := e.Source
	if f == "" {
		f = e.File
	}
	if f = mediaExt.ReplaceAllString(filepath.Base(f), ""); nameKey.MatchString(f) {
		return f
	}
	return ""
}

func namesPath() string { return filepath.Join(*stateDir, "names.json") }

func loadNames() map[string]string {
	m := map[string]string{}
	if *stateDir == "" {
		return m
	}
	if b, err := os.ReadFile(namesPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

// handleName saves (or with an empty name, removes) the real name for a rip.
func handleName(w http.ResponseWriter, r *http.Request) {
	if *stateDir == "" {
		http.Error(w, "Names are off (set STATE_DIR)", http.StatusNotFound)
		return
	}
	if !postOnly(w, r) {
		return
	}
	key := r.FormValue("key")
	name := strings.Join(strings.Fields(badNameRun.ReplaceAllString(r.FormValue("name"), " ")), " ")
	if !nameKey.MatchString(key) || len(name) > 200 {
		http.Error(w, "Bad key or name too long", http.StatusBadRequest)
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	m := loadNames()
	if name == "" {
		delete(m, key)
	} else {
		m[key] = name
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := namesPath() + ".tmp"
	err := os.WriteFile(tmp, append(b, '\n'), 0o644)
	if err == nil {
		err = os.Rename(tmp, namesPath())
	}
	if err != nil {
		log.Printf("name: %v", err)
		http.Error(w, "Could not save names.json (is STATE_DIR mounted writable?)", http.StatusInternalServerError)
		return
	}
	log.Printf("name for %s set to %q", key, name)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleClear hides everything finished / failed up to now. section=finished|problems,
// undo=1 brings it all back.
func handleClear(w http.ResponseWriter, r *http.Request) {
	if *stateDir == "" {
		http.Error(w, "Clear is off (set STATE_DIR)", http.StatusNotFound)
		return
	}
	if !postOnly(w, r) {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	cs := loadState()
	t := time.Now()
	if r.FormValue("undo") == "1" {
		t = time.Time{}
	}
	switch r.FormValue("section") {
	case "finished":
		cs.FinishedCleared = t
	case "problems":
		cs.ProblemsCleared = t
	default:
		http.Error(w, "Bad section", http.StatusBadRequest)
		return
	}
	if err := saveState(cs); err != nil {
		log.Printf("clear: %v", err)
		http.Error(w, "Could not save state.json (is STATE_DIR mounted writable?)", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- Logs ----------

type LogFile struct {
	Name    string
	Size    int64
	ModTime time.Time
}

func listLogs() ([]LogFile, error) {
	entries, err := os.ReadDir(*logDir)
	if err != nil {
		return nil, err
	}
	var logs []LogFile
	for _, e := range entries {
		if !e.Type().IsRegular() || !isAllowedLog(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		logs = append(logs, LogFile{Name: e.Name(), Size: fi.Size(), ModTime: fi.ModTime()})
	}
	sort.Slice(logs, func(i, j int) bool { return logs[i].ModTime.After(logs[j].ModTime) })
	return logs, nil
}

// jobStamp is the _YYYYmmdd_HHMMSS suffix autorip.sh adds to file names.
var jobStamp = regexp.MustCompile(`_[0-9]{8}_[0-9]{6}$`)

// allowedLog matches the only logs the dashboard will show: the per-job rip
// logs (autorip_sr0_20261115_230000.log) and encode.log. Anything else in the
// folder stays hidden.
var allowedLog = regexp.MustCompile(`^(autorip_[A-Za-z0-9]+_[0-9]{8}_[0-9]{6}|encode)\.log$`)

func isAllowedLog(name string) bool { return allowedLog.MatchString(name) }

var errBadLog = errors.New("no such log")

// logPath only allows a plain file name that is directly inside the log folder.
func logPath(name string) (string, error) {
	if name != filepath.Base(name) || !isAllowedLog(name) {
		return "", errBadLog
	}
	p := filepath.Join(*logDir, name)
	fi, err := os.Lstat(p) // Lstat: refuse symlinks pointing out of the folder
	if err != nil || !fi.Mode().IsRegular() {
		return "", errBadLog
	}
	return p, nil
}

// tailFile returns the last n lines of a file (n <= 0 = everything within
// maxLogBytes) and whether the beginning was cut off.
func tailFile(path string, n int) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", false, err
	}

	var start int64
	if fi.Size() > maxLogBytes {
		start = fi.Size() - maxLogBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", false, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLogBytes))
	if err != nil {
		return "", false, err
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	cut := start > 0
	if cut && len(lines) > 0 {
		lines = lines[1:] // first line is probably partial
	}
	for i, l := range lines {
		if k := strings.LastIndexByte(l, '\r'); k >= 0 {
			lines[i] = l[k+1:] // progress output: keep only the final redraw
		}
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
		cut = true
	}
	return strings.Join(lines, "\n"), cut, nil
}

func parseLines(r *http.Request) (int, string) {
	v := r.URL.Query().Get("lines")
	if v == "all" {
		return 0, "all"
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n, v
	}
	return defaultLines, strconv.Itoa(defaultLines)
}

// ---------- HTTP ----------

type Page struct {
	Title   string
	Nav     string
	Refresh int
	Data    any
}

var funcs = template.FuncMap{
	"ago":  ago,
	"when": func(t time.Time) string { return t.Local().Format("Jan 2, 15:04") },
	"iso":  func(t time.Time) string { return t.Format(time.RFC3339) },
	"size": humanSize,
	"hm":   hm,
	// named bundles what the "title" template needs: the disc title, the
	// real name, and whether the rename box is shown and still affects the file.
	"named": func(key, title, name string, canEdit, beforeEncode bool) map[string]any {
		return map[string]any{"Key": key, "Title": title, "Name": name, "Edit": canEdit && key != "", "Before": beforeEncode}
	},
	"pct": func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
	"finishAt": func(eta float64) string {
		t := time.Now().Add(time.Duration(eta * float64(time.Second))).Local()
		if t.YearDay() == time.Now().Local().YearDay() {
			return t.Format("15:04")
		}
		return t.Format("Mon 15:04")
	},
	"lineClass": func(l string) string {
		u := strings.ToUpper(l)
		switch {
		case strings.Contains(u, "WARN"):
			return "warn"
		case strings.Contains(u, "FAILED") || strings.Contains(u, "ERROR"):
			return "bad"
		case strings.Contains(u, "DONE:") || strings.Contains(u, "FINISHED"):
			return "good"
		}
		return ""
	},
	"lines": func(s string) []string { return strings.Split(s, "\n") },
	"inc":   func(i int) int { return i + 1 },
	"logOK": isAllowedLog,
}

func page(name string) *template.Template {
	// KyberForge: templates/kyberforge.html defines the optional "kyberforge" block.
	return template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/kyberforge.html", "templates/"+name))
}

var (
	dashTmpl    = page("dashboard.html")
	logsTmpl    = page("logs.html")
	logViewTmpl = page("logview.html")
)

func render(w http.ResponseWriter, t *template.Template, p Page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout", p); err != nil {
		log.Printf("template: %v", err)
	}
}

func handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	render(w, dashTmpl, Page{Title: "Dashboard", Nav: "home", Refresh: *refreshS, Data: buildStatus(r.URL.Query().Get("all") == "1")})
}

func handleStatusJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(buildStatus(r.URL.Query().Get("all") == "1"))
}

func handleLogs(w http.ResponseWriter, r *http.Request) {
	logs, err := listLogs()
	data := struct {
		Logs []LogFile
		Dir  string
		Err  string
	}{Logs: logs, Dir: *logDir}
	if err != nil {
		data.Err = err.Error()
	}
	render(w, logsTmpl, Page{Title: "Logs", Nav: "logs", Data: data})
}

func handleLogView(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	p, err := logPath(name)
	if err != nil {
		http.Error(w, "Log not found", http.StatusNotFound)
		return
	}
	n, lines := parseLines(r)
	text, cut, err := tailFile(p, n)
	if err != nil {
		http.Error(w, "Could not read log", http.StatusInternalServerError)
		return
	}
	fi, _ := os.Stat(p)
	data := struct {
		Name, Text, Lines string
		Cut               bool
		Size              int64
		ModTime           time.Time
		Choices           []string
	}{name, text, lines, cut, fi.Size(), fi.ModTime(), []string{"200", "500", "2000", "all"}}
	render(w, logViewTmpl, Page{Title: name, Nav: "logs", Data: data})
}

// handleLogRaw serves plain text. ?download=1 sends the whole file.
func handleLogRaw(w http.ResponseWriter, r *http.Request) {
	p, err := logPath(r.URL.Query().Get("name"))
	if err != nil {
		http.Error(w, "Log not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(p)))
		http.ServeFile(w, r, p)
		return
	}
	n, _ := parseLines(r)
	text, cut, err := tailFile(p, n)
	if err != nil {
		http.Error(w, "Could not read log", http.StatusInternalServerError)
		return
	}
	if fi, err := os.Stat(p); err == nil {
		w.Header().Set("X-Log-Size", strconv.FormatInt(fi.Size(), 10))
	}
	w.Header().Set("X-Log-Cut", strconv.FormatBool(cut))
	io.WriteString(w, text)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		h := int(d.Hours())
		if m := int(d.Minutes()) % 60; h < 10 && m > 0 {
			return fmt.Sprintf("%dh %dm ago", h, m)
		}
		return fmt.Sprintf("%dh ago", h)
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

func humanSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func main() {
	flag.Parse()
	dirs := []struct{ name, path string }{{"rip root", *ripRoot}, {"log folder", *logDir}}
	if *stateDir != "" {
		dirs = append(dirs, struct{ name, path string }{"state folder", *stateDir})
	}
	for _, d := range dirs {
		if fi, err := os.Stat(d.path); err != nil || !fi.IsDir() {
			log.Printf("WARNING: %s %s is not a readable folder (check the path, mount or permissions)", d.name, d.path)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", handleDashboard)
	mux.HandleFunc("/api/status", handleStatusJSON)
	mux.HandleFunc("/api/eject", handleEject)
	mux.HandleFunc("/api/clear", handleClear)
	mux.HandleFunc("/api/name", handleName)
	mux.HandleFunc(kfIngestPath, handleKyberForgeIngest) // KyberForge: push endpoint
	mux.HandleFunc("/logs", handleLogs)
	mux.HandleFunc("/logs/view", handleLogView)
	mux.HandleFunc("/logs/raw", handleLogRaw)

	srv := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("Dashboard on %s (rip root %s, logs %s, state %q, eject %v, keep-days %d)", *listen, *ripRoot, *logDir, *stateDir, *ejectOn, *keepDays)
	logKyberForgeConfig() // KyberForge
	log.Fatal(srv.ListenAndServe())
}