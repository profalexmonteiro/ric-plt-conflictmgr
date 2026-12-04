// Package csvresults writes the CSV result files of the CMF evaluation of
// Adamczyk & Kliks, in the exact layout of the "simulation_results" directory
// of their supplementary repository (https://github.com/czezy/O-RAN_CMF_CM2023):
//
//	<directory>/<scenario>/<kind>_<Wed_Aug_3_16-34-11_2022>_<usersPerBS>_<tag>.csv
//
//	avail   time,availability                                mean BS availability (load = 1 - avail)
//	satis   time,satisfaction                                mean user satisfaction
//	lb      time,lb ratio                                    Jain's index of the BS loads
//	cb      time,user,x pos,y pos                            call blockades
//	rlf     time,current bs,user,conn_sinr,x pos,y pos       radio link failures
//	ho      time,previous bs,current bs,user,conn_sinr,x pos,y pos   handovers
//	pp      time,current bs,user,conn_sinr,x pos,y pos,ho pp time    ping-pong handovers
//	bs-<id> time,current bs,availability,cio,hyst,ttt        per-BS availability and parameters
//
// Rows end with "\r\n" (Python csv.writer), floats are Python repr() strings,
// with scenario/tag "no_CM"/"MROMLB" (CM disabled), "prio_MRO"/"prioMRO" and
// "prio_MLB"/"prioMLB" (CR Agent prioritising MRO or MLB).
//
// The CM component does not see the users, so the RAN (the ns-3 scenario or a
// KPI collector) reports the handover, RLF and call blockade events and the
// per-BS availability / mean user satisfaction samples over REST. The CM
// itself provides what it knows: the cio / hyst / ttt values in effect, i.e.
// the last decisions it allowed, the ping-pong handovers (derived from the
// handovers with the paper's rule, a return to the previous BS within 10 s),
// the network availability (numpy mean) and the lb ratio.
package csvresults

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrInvalid marks invalid input (HTTP 400).
var ErrInvalid = errors.New("invalid results input")

// Sampling modes.
const (
	// SamplingTimer: the CM polls every SampleInterval, like the reference
	// simulator ("network performance indicators were polled every second");
	// rows are stamped 0.0, 1.0, 2.0 ... seconds since the start of the run
	// and carry the last reported values.
	SamplingTimer = "timer"
	// SamplingReport: one row per reported sample, stamped with its time.
	SamplingReport = "report"
)

// Event types.
const (
	EventHandover     = "handover"
	EventRLF          = "rlf"
	EventCallBlockade = "callBlockade"
)

// Parameter names of the bs-<id> columns (CMF control message targetParameter).
const (
	ParamCIO  = "HOMeasurementOffset"
	ParamHyst = "HOHysteresis"
	ParamTTT  = "HOTimeToTrigger"
)

// Config of the recorder.
type Config struct {
	// Directory holding the scenario directories ("results").
	Directory string
	// Scenario directory and file tag, e.g. "prio_MRO" / "prioMRO".
	Scenario string
	Tag      string
	// UsersPerBS is the number in the file names (20 in the reference runs).
	UsersPerBS int
	// Cells are the BS ids, in the order used for the network KPIs; one
	// bs-<id> file each. Empty: cells are learnt from the samples.
	Cells []string
	// Sampling is SamplingTimer or SamplingReport.
	Sampling       string
	SampleInterval time.Duration
	// PingPongPeriod: a handover back to the previous BS within this period
	// is a ping-pong (10 s in the reference simulation).
	PingPongPeriod time.Duration
	// Initial cio [dB], hyst [dB] and ttt [s] of every BS before any decision
	// (0.0, 1.0 and 0.08 in all reference bs files).
	InitialCIO, InitialHyst, InitialTTT float64
}

// DefaultConfig matches the reference simulation: 19 BSs with ids 1..19,
// 20 users per BS, polling every second, 10 s ping-pong period.
func DefaultConfig() Config {
	cells := make([]string, 19)
	for i := range cells {
		cells[i] = strconv.Itoa(i + 1)
	}
	return Config{
		Directory:      "results",
		UsersPerBS:     20,
		Cells:          cells,
		Sampling:       SamplingTimer,
		SampleInterval: time.Second,
		PingPongPeriod: 10 * time.Second,
		InitialCIO:     0.0,
		InitialHyst:    1.0,
		InitialTTT:     0.08,
	}
}

// ScenarioNames returns the scenario directory and file tag of the reference
// repository for a CR Agent mode ("disabled", "none", "priority") and its
// priority list: "no_CM"/<xApps concatenated> without conflict resolution,
// "prio_<first>"/"prio<first>" with prioritisation.
func ScenarioNames(mode string, priority, xapps []string) (scenario, tag string) {
	if mode == "priority" && len(priority) > 0 {
		return "prio_" + priority[0], "prio" + priority[0]
	}
	return "no_CM", strings.Join(xapps, "")
}

var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

const (
	maxCells = 1024
	maxUsers = 1 << 17
)

func validName(s string) bool { return namePattern.MatchString(s) && s != "-" }

func (c *Config) validate() error {
	if c.Directory == "" {
		return errors.New("results: empty directory")
	}
	if !validName(c.Scenario) || !validName(c.Tag) {
		return fmt.Errorf("results: scenario %q and tag %q must match %s", c.Scenario, c.Tag, namePattern)
	}
	if c.UsersPerBS < 0 {
		return errors.New("results: negative usersPerBS")
	}
	if len(c.Cells) > maxCells {
		return fmt.Errorf("results: more than %d cells", maxCells)
	}
	seen := map[string]bool{}
	for _, id := range c.Cells {
		if !validName(id) || seen[id] {
			return fmt.Errorf("results: invalid or duplicate cell id %q", id)
		}
		seen[id] = true
	}
	switch c.Sampling {
	case SamplingTimer:
		if c.SampleInterval <= 0 {
			return errors.New("results: sampleInterval must be positive")
		}
	case SamplingReport:
	default:
		return fmt.Errorf("results: sampling must be %s or %s", SamplingTimer, SamplingReport)
	}
	if c.PingPongPeriod < 0 {
		return errors.New("results: negative pingPongPeriod")
	}
	return nil
}

// ID is a user or BS id: a JSON integer or string, written as is.
type ID string

// UnmarshalJSON accepts 12 or "12".
func (id *ID) UnmarshalJSON(b []byte) error {
	var s string
	if len(b) > 0 && b[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	} else {
		var n json.Number
		if err := json.Unmarshal(b, &n); err != nil {
			return err
		}
		if _, err := n.Int64(); err != nil {
			return fmt.Errorf("id %s is not an integer", n)
		}
		s = n.String()
	}
	*id = ID(s)
	return nil
}

// Event is a RAN event reported to the CM.
type Event struct {
	// Type: "handover", "rlf" or "callBlockade".
	Type string `json:"type"`
	// Time in seconds since the start of the run (simulation time); omitted:
	// the CM's elapsed time.
	Time       *float64 `json:"time,omitempty"`
	User       ID       `json:"user"`
	PreviousBS ID       `json:"previousBs,omitempty"`
	CurrentBS  ID       `json:"currentBs,omitempty"`
	ConnSINR   *float64 `json:"connSinr,omitempty"`
	X          *float64 `json:"x"`
	Y          *float64 `json:"y"`
}

// CellSample is the availability (free / all PRBs) of one BS.
type CellSample struct {
	ID           ID       `json:"id"`
	Availability *float64 `json:"availability"`
}

// Sample is a periodic KPI report.
type Sample struct {
	Time  *float64     `json:"time,omitempty"`
	Cells []CellSample `json:"cells,omitempty"`
	// Satisfaction is the mean user satisfaction; alternatively
	// UserSatisfaction lists the satisfaction of every connected user.
	// Neither, or an empty list: no connected user (nan).
	Satisfaction     *float64  `json:"satisfaction,omitempty"`
	UserSatisfaction []float64 `json:"userSatisfaction,omitempty"`
}

// RunInfo describes the current set of files.
type RunInfo struct {
	Directory string    `json:"directory"`
	Scenario  string    `json:"scenario"`
	Started   time.Time `json:"started"`
	Sampling  string    `json:"sampling"`
	Files     []string  `json:"files"`
	Rows      int64     `json:"rows"`
}

type csvFile struct {
	path string
	f    *os.File
	w    *bufio.Writer
}

type params struct{ cio, hyst, ttt float64 }

type lastHandover struct {
	t        float64
	from, to string
}

// Recorder writes the result files of one run.
type Recorder struct {
	cfg Config
	now func() time.Time

	mu      sync.Mutex
	start   time.Time
	dir     string
	files   map[string]*csvFile
	order   []string // kinds, in creation order
	cells   []string
	avail   map[string]float64
	satis   float64
	params  map[string]*params
	lastHO  map[string]lastHandover
	tick    int64
	rows    int64
	closed  bool
	stop    chan struct{}
	stopped chan struct{}
}

// Option configures a Recorder.
type Option func(*Recorder)

// WithClock replaces time.Now.
func WithClock(now func() time.Time) Option { return func(r *Recorder) { r.now = now } }

// New creates the scenario directory and the files of a first run. Call
// Start to begin timer sampling and Close at the end.
func New(cfg Config, opts ...Option) (*Recorder, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	r := &Recorder{cfg: cfg, now: time.Now, params: map[string]*params{}}
	for _, o := range opts {
		o(r)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.openRun(); err != nil {
		return nil, err
	}
	return r, nil
}

// ctimeStamp is the reference timestamp: "_".join(time.ctime().split()) with
// ':' replaced by '-', e.g. Wed_Aug_3_16-34-11_2022.
func ctimeStamp(t time.Time) string {
	return fmt.Sprintf("%s_%s_%d_%02d-%02d-%02d_%d", t.Weekday().String()[:3], t.Month().String()[:3],
		t.Day(), t.Hour(), t.Minute(), t.Second(), t.Year())
}

var headers = map[string]string{
	"avail": "time,availability",
	"cb":    "time,user,x pos,y pos",
	"ho":    "time,previous bs,current bs,user,conn_sinr,x pos,y pos",
	"lb":    "time,lb ratio",
	"pp":    "time,current bs,user,conn_sinr,x pos,y pos,ho pp time",
	"rlf":   "time,current bs,user,conn_sinr,x pos,y pos",
	"satis": "time,satisfaction",
}

const bsHeader = "time,current bs,availability,cio,hyst,ttt"

// openRun opens a new set of files; r.mu held.
func (r *Recorder) openRun() error {
	r.dir = filepath.Join(r.cfg.Directory, r.cfg.Scenario)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return fmt.Errorf("results: %w", err)
	}
	r.start = r.now()
	r.files = map[string]*csvFile{}
	r.order = nil
	r.cells = nil
	r.avail = map[string]float64{}
	r.satis = math.NaN()
	r.lastHO = map[string]lastHandover{}
	r.tick = 0
	r.rows = 0
	for _, k := range []string{"avail", "ho", "pp", "rlf", "cb", "lb", "satis"} {
		if err := r.open(k, headers[k]); err != nil {
			r.closeFiles()
			return err
		}
	}
	for _, id := range r.cfg.Cells {
		if err := r.addCell(id); err != nil {
			r.closeFiles()
			return err
		}
	}
	return nil
}

func (r *Recorder) open(kind, header string) error {
	name := fmt.Sprintf("%s_%s_%d_%s.csv", kind, ctimeStamp(r.now()), r.cfg.UsersPerBS, r.cfg.Tag)
	p := filepath.Join(r.dir, name)
	// O_EXCL: never overwrite the results of another run.
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("results: %w", err)
	}
	cf := &csvFile{path: p, f: f, w: bufio.NewWriter(f)}
	r.files[kind] = cf
	r.order = append(r.order, kind)
	return r.write(cf, header)
}

func (r *Recorder) addCell(id string) error {
	if len(r.cells) >= maxCells {
		return fmt.Errorf("%w: more than %d cells", ErrInvalid, maxCells)
	}
	if err := r.open("bs-"+id, bsHeader); err != nil {
		return err
	}
	r.cells = append(r.cells, id)
	r.avail[id] = math.NaN()
	return nil
}

func (r *Recorder) write(cf *csvFile, fields ...string) error {
	// Python csv.writer rows: "," separated, "\r\n" terminated.
	if _, err := cf.w.WriteString(strings.Join(fields, ",") + "\r\n"); err != nil {
		return fmt.Errorf("results: %s: %w", cf.path, err)
	}
	return nil
}

func (r *Recorder) row(kind string, fields ...string) error {
	r.rows++
	return r.write(r.files[kind], fields...)
}

func (r *Recorder) flush() error {
	var first error
	for _, k := range r.order {
		if err := r.files[k].w.Flush(); err != nil && first == nil {
			first = fmt.Errorf("results: %s: %w", r.files[k].path, err)
		}
	}
	return first
}

func (r *Recorder) closeFiles() error {
	first := r.flush()
	for _, k := range r.order {
		if err := r.files[k].f.Close(); err != nil && first == nil {
			first = fmt.Errorf("results: %w", err)
		}
	}
	r.files = map[string]*csvFile{}
	r.order = nil
	return first
}

func (r *Recorder) elapsed() float64 { return r.now().Sub(r.start).Seconds() }

func (r *Recorder) paramsOf(cell string) *params {
	p := r.params[cell]
	if p == nil {
		p = &params{cio: r.cfg.InitialCIO, hyst: r.cfg.InitialHyst, ttt: r.cfg.InitialTTT}
		r.params[cell] = p
	}
	return p
}

// ObserveDecision records a decision that took effect: a targetCell decision
// on HOMeasurementOffset (cio), HOHysteresis (hyst) or HOTimeToTrigger (ttt).
// Other parameters and non-numeric values are ignored. The value stays in
// effect, as a RAN configuration does, until the next decision.
func (r *Recorder) ObserveDecision(cell, parameter, value string) {
	cell = strings.TrimSpace(cell)
	v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || !validName(cell) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.params[cell]; !known && len(r.params) >= maxCells {
		return
	}
	p := r.paramsOf(cell)
	switch parameter {
	case ParamCIO:
		p.cio = v
	case ParamHyst:
		p.hyst = v
	case ParamTTT:
		p.ttt = v
	}
}

func finite(name string, v *float64) (float64, error) {
	if v == nil {
		return 0, fmt.Errorf("%w: missing %s", ErrInvalid, name)
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		return 0, fmt.Errorf("%w: %s is not finite", ErrInvalid, name)
	}
	return *v, nil
}

func checkID(name string, id ID) error {
	if !validName(string(id)) {
		return fmt.Errorf("%w: %s %q must match %s", ErrInvalid, name, id, namePattern)
	}
	return nil
}

type preparedEvent struct {
	e             Event
	t, sinr, x, y float64
}

func (r *Recorder) prepare(e Event) (preparedEvent, error) {
	p := preparedEvent{e: e}
	var err error
	if e.Time != nil {
		if p.t, err = finite("time", e.Time); err != nil {
			return p, err
		}
	}
	if err = checkID("user", e.User); err != nil {
		return p, err
	}
	if p.x, err = finite("x", e.X); err != nil {
		return p, err
	}
	if p.y, err = finite("y", e.Y); err != nil {
		return p, err
	}
	switch e.Type {
	case EventHandover:
		if err = checkID("previousBs", e.PreviousBS); err != nil {
			return p, err
		}
		fallthrough
	case EventRLF:
		if err = checkID("currentBs", e.CurrentBS); err != nil {
			return p, err
		}
		if p.sinr, err = finite("connSinr", e.ConnSINR); err != nil {
			return p, err
		}
	case EventCallBlockade:
	default:
		return p, fmt.Errorf("%w: event type %q (want %s, %s or %s)", ErrInvalid, e.Type,
			EventHandover, EventRLF, EventCallBlockade)
	}
	return p, nil
}

// RecordEvents writes handover (and the derived ping-pong), RLF and call
// blockade rows. The batch is validated first: nothing is written when an
// event is invalid.
func (r *Recorder) RecordEvents(events []Event) error {
	prepared := make([]preparedEvent, 0, len(events))
	for i, e := range events {
		p, err := r.prepare(e)
		if err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
		prepared = append(prepared, p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("results: recorder closed")
	}
	for _, p := range prepared {
		t := p.t
		if p.e.Time == nil {
			t = r.elapsed()
		}
		var err error
		switch p.e.Type {
		case EventHandover:
			err = r.handover(t, p)
		case EventRLF:
			err = r.row("rlf", PyFloat(t), string(p.e.CurrentBS), string(p.e.User), PyFloat(p.sinr),
				PyFloat(p.x), PyFloat(p.y))
		case EventCallBlockade:
			err = r.row("cb", PyFloat(t), string(p.e.User), PyFloat(p.x), PyFloat(p.y))
		}
		if err != nil {
			return err
		}
	}
	return r.flush()
}

// handover writes the ho row and, when the user returns to the BS it left
// within PingPongPeriod, the pp row (attributed to the BS returned to, with
// the time between both handovers).
func (r *Recorder) handover(t float64, p preparedEvent) error {
	user, from, to := string(p.e.User), string(p.e.PreviousBS), string(p.e.CurrentBS)
	if err := r.row("ho", PyFloat(t), from, to, user, PyFloat(p.sinr), PyFloat(p.x), PyFloat(p.y)); err != nil {
		return err
	}
	last, ok := r.lastHO[user]
	if ok && last.from == to && last.to == from && t-last.t <= r.cfg.PingPongPeriod.Seconds() {
		if err := r.row("pp", PyFloat(t), to, user, PyFloat(p.sinr), PyFloat(p.x), PyFloat(p.y),
			PyFloat(t-last.t)); err != nil {
			return err
		}
	}
	if !ok && len(r.lastHO) >= maxUsers {
		r.pruneHandovers(t)
		if len(r.lastHO) >= maxUsers {
			return nil
		}
	}
	r.lastHO[user] = lastHandover{t: t, from: from, to: to}
	return nil
}

func (r *Recorder) pruneHandovers(now float64) {
	for u, h := range r.lastHO {
		if now-h.t > r.cfg.PingPongPeriod.Seconds() {
			delete(r.lastHO, u)
		}
	}
}

// RecordSample stores the reported per-BS availability and user
// satisfaction. In report mode it also writes the avail, lb, satis and bs-<id>
// rows of that instant; in timer mode the next poll writes them.
func (r *Recorder) RecordSample(s Sample) error {
	if s.Time != nil {
		if _, err := finite("time", s.Time); err != nil {
			return err
		}
	}
	avail := make(map[string]float64, len(s.Cells))
	for _, c := range s.Cells {
		if err := checkID("cell id", c.ID); err != nil {
			return err
		}
		a, err := finite("availability of cell "+string(c.ID), c.Availability)
		if err != nil {
			return err
		}
		if a < 0 || a > 1 {
			return fmt.Errorf("%w: availability of cell %s outside [0, 1]", ErrInvalid, c.ID)
		}
		avail[string(c.ID)] = a
	}
	satis := math.NaN()
	switch {
	case s.Satisfaction != nil:
		v, err := finite("satisfaction", s.Satisfaction)
		if err != nil {
			return err
		}
		satis = v
	case len(s.UserSatisfaction) > 0:
		for _, v := range s.UserSatisfaction {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return fmt.Errorf("%w: userSatisfaction is not finite", ErrInvalid)
			}
		}
		satis = meanOf(s.UserSatisfaction)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("results: recorder closed")
	}
	for id := range avail {
		if _, ok := r.avail[id]; !ok {
			if len(r.cfg.Cells) > 0 {
				return fmt.Errorf("%w: unknown cell %s (configured cells: %v)", ErrInvalid, id, r.cfg.Cells)
			}
		}
	}
	// Cells learnt from the samples (no configured cells), in report order.
	for _, c := range s.Cells {
		id := string(c.ID)
		if _, ok := r.avail[id]; !ok {
			if err := r.addCell(id); err != nil {
				return err
			}
		}
	}
	for id, a := range avail {
		r.avail[id] = a
	}
	r.satis = satis
	if r.cfg.Sampling != SamplingReport {
		return nil
	}
	t := r.elapsed()
	if s.Time != nil {
		t = *s.Time
	}
	if err := r.writeSample(t); err != nil {
		return err
	}
	return r.flush()
}

// writeSample writes the avail, lb, satis and bs-<id> rows; r.mu held.
func (r *Recorder) writeSample(t float64) error {
	ts := PyFloat(t)
	av := make([]float64, len(r.cells))
	loads := make([]float64, len(r.cells))
	for i, id := range r.cells {
		av[i] = r.avail[id]
		loads[i] = 1 - av[i]
	}
	if err := r.row("avail", ts, PyFloat(numpyMean(av))); err != nil {
		return err
	}
	if err := r.row("lb", ts, PyFloat(jainIndex(loads))); err != nil {
		return err
	}
	if err := r.row("satis", ts, PyFloat(r.satis)); err != nil {
		return err
	}
	for i, id := range r.cells {
		p := r.paramsOf(id)
		if err := r.row("bs-"+id, ts, id, PyFloat(av[i]), PyFloat(p.cio), PyFloat(p.hyst), PyFloat(p.ttt)); err != nil {
			return err
		}
	}
	return nil
}

// Poll writes one timer sample (time = ticks * SampleInterval). Start calls it
// at 0 s and then every SampleInterval; it is exported for tests.
func (r *Recorder) Poll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("results: recorder closed")
	}
	t := float64(r.tick) * r.cfg.SampleInterval.Seconds()
	r.tick++
	if err := r.writeSample(t); err != nil {
		return err
	}
	return r.flush()
}

// Start begins timer sampling (no-op in report mode). onError receives write
// errors of the background polls.
func (r *Recorder) Start(onError func(error)) {
	if r.cfg.Sampling != SamplingTimer {
		return
	}
	r.mu.Lock()
	if r.stop != nil || r.closed {
		r.mu.Unlock()
		return
	}
	r.stop, r.stopped = make(chan struct{}), make(chan struct{})
	stop, stopped := r.stop, r.stopped
	r.mu.Unlock()
	go func() {
		defer close(stopped)
		tk := time.NewTicker(r.cfg.SampleInterval)
		defer tk.Stop()
		for {
			if err := r.Poll(); err != nil && onError != nil {
				onError(err)
			}
			select {
			case <-stop:
				return
			case <-tk.C:
			}
		}
	}()
}

func (r *Recorder) stopTimer() {
	r.mu.Lock()
	stop, stopped := r.stop, r.stopped
	r.stop, r.stopped = nil, nil
	r.mu.Unlock()
	if stop != nil {
		close(stop)
		<-stopped
	}
}

// Restart closes the current files and opens a new run (new file names, time
// back to 0). The cio / hyst / ttt in effect are kept: they are the RAN
// configuration, not per-run data.
func (r *Recorder) Restart(onError func(error)) (RunInfo, error) {
	timer := r.stopTimerIfRunning()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return RunInfo{}, errors.New("results: recorder closed")
	}
	if ctimeStamp(r.now()) == ctimeStamp(r.start) {
		r.mu.Unlock()
		if timer {
			r.Start(onError)
		}
		return RunInfo{}, fmt.Errorf("%w: a run was started in this second, retry in 1 s", ErrInvalid)
	}
	err := r.closeFiles()
	if err == nil {
		err = r.openRun()
	}
	if err != nil {
		// No usable file set any more.
		r.closed = true
	}
	r.mu.Unlock()
	if err != nil {
		return RunInfo{}, err
	}
	if timer {
		r.Start(onError)
	}
	return r.Info(), nil
}

func (r *Recorder) stopTimerIfRunning() bool {
	r.mu.Lock()
	running := r.stop != nil
	r.mu.Unlock()
	if running {
		r.stopTimer()
	}
	return running
}

// Info describes the current run.
func (r *Recorder) Info() RunInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	info := RunInfo{Directory: r.dir, Scenario: r.cfg.Scenario, Started: r.start, Sampling: r.cfg.Sampling,
		Rows: r.rows, Files: []string{}}
	for _, k := range r.order {
		info.Files = append(info.Files, filepath.Base(r.files[k].path))
	}
	return info
}

// Close stops sampling and closes the files.
func (r *Recorder) Close() error {
	r.stopTimer()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	return r.closeFiles()
}
