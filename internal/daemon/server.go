// Package daemon is pekoed: the single owner of worktrees, sessions, state
// and review records. Every client (TUI, CLI, Neovim, Chrome, MCP) is a thin
// display layer over the JSON Lines API served here (see docs/api.md).
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pekoe/internal/config"
	"pekoe/internal/engine"
	"pekoe/internal/errcatch"
	"pekoe/internal/gitx"
	"pekoe/internal/paths"
	"pekoe/internal/sandbox"
	"pekoe/internal/state"
)

// Version is set at build time with -ldflags "-X pekoe/internal/daemon.Version=…"
// (GoReleaser for releases, git describe in the Makefile); "dev" otherwise.
var Version = "dev"

type Request struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	// Token is the human token (human.go), sent by the TUI, the CLI and
	// Neovim; the human-only methods are refused without it.
	Token string `json:"token,omitempty"`
	// Session is the client's $PEKOE_SESSION: what it says it is. Kept as
	// Caller.Claimed only; who called is told from the process (caller.go).
	Session string `json:"session,omitempty"`
}

type Response struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Result any             `json:"result"`
	Error  string          `json:"error,omitempty"`
}

type Event struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

// connQueue is how many messages may wait for a connection's writer.
const connQueue = 4096

// conn is one client connection. Everything written to it goes through one
// queue and one writer goroutine, so messages arrive in the order they were
// queued (a goroutine per message let two session.updated swap, leaving the
// client on the older state).
type conn struct {
	c      net.Conn
	mu     sync.Mutex // subs, human, closed
	subs   []string
	human  bool // a subscribe carried the human token: every event, not only agentEvents
	closed bool
	out    chan []byte
	done   chan struct{} // closed with the connection
}

func newConn(nc net.Conn) *conn {
	c := &conn{c: nc, out: make(chan []byte, connQueue), done: make(chan struct{})}
	go c.writer()
	return c
}

func (c *conn) writer() {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.out:
			c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.c.Write(b); err != nil {
				c.shut()
				return
			}
		}
	}
}

// shut closes the connection (once).
func (c *conn) shut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.done)
		c.c.Close()
	}
}

// send queues a response; it waits for room (a client that reads nothing
// for 5 seconds is dropped, as a blocked write was before).
func (c *conn) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	select {
	case c.out <- b:
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.shut()
	}
}

// event queues an event line; when the queue is full the event is dropped
// (the client drops events it cannot keep up with too, and the periodic
// session.updated catches up).
func (c *conn) event(b []byte) {
	select {
	case c.out <- b:
	case <-c.done:
	default:
	}
}

func (c *conn) wants(ev string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.human && !agentEvent(ev) {
		return false
	}
	for _, s := range c.subs {
		if s == "*" || strings.HasPrefix(ev, s) {
			return true
		}
	}
	return false
}

type Daemon struct {
	DB *state.DB
	// changeSame caches merge.go's sameChange per repo, pair of commits and base commit
	changeSame sync.Map
	// mergeLogged is the last merge check merge.go logged per session after pekoe land
	mergeLogged sync.Map
	Eng         engine.Engine
	// Global is config.toml as pekoed uses it now: replaced (never changed
	// in place) when the file changes (config.go). Read it with cfg().
	Global     *config.Global
	cfgMu      sync.RWMutex
	started    *config.Global // what pekoed started with ([http], [web], [sandbox] stay)
	cfgRaw     []byte         // config.toml's contents behind Global
	cfgRestart []string       // settings changed that wait for a restart
	cfgWaiting []string       // the same key by key (config.RestartKeys), for config.show
	// sbx wraps the commands that come from a worktree (internal/sandbox)
	sbx     *sandbox.Sandbox
	ln      net.Listener
	lock    *os.File // flock on pekoed.lock, held for the daemon's lifetime (lock.go)
	sockID  fileID   // the socket file this daemon created
	httpSrv *http.Server
	// http is what the extension's port came to (listenHTTP): the port
	// pekoed listens on, or why it does not. Not the configured port:
	// another pekoed may hold that one.
	http    httpListen
	token   string
	web     webState // phone UI on the tailnet ([web], web.go / webts.go)
	gui     guiState // the local GUI on 127.0.0.1 ([gui], gui.go)
	authKey string   // TS_AUTHKEY, taken out of the environment (takeAuthKeyEnv)

	humanToken string // unlocks the human-only methods over the socket (human.go)

	mu          sync.Mutex
	runMu       sync.Mutex // run.start / run.close, one at a time (lifecycle.go)
	devMu       sync.Mutex // starting, stopping and seeing the end of dev hooks (devlog.go)
	devlog      devLogs    // the dev hooks' logs (devlog.go)
	tapiMu      sync.Mutex // tapi.open / restart / reset, one at a time (tapi.go)
	tapi        tapiState  // tapi chat, in memory only (tapi.go; under mu)
	tapiKilled  tapiKill   // the conversation pekoe last killed with tapi's window (tapi.go; under mu)
	saveMu      sync.Mutex // orders session writes to state.db against rm (sessions.go persist)
	evMu        sync.Mutex // held from a change under mu to its emit, so events go out in change order
	sessions    map[string]*state.Session
	conns       map[*conn]bool
	cancels     map[string]*creation // creating sessions (session_new.go)
	queueMu     sync.Mutex           // one pumpQueue at a time (queue.go)
	newMu       sync.Mutex           // from a new session's checks to its registration (lockNew)
	queueKick   chan struct{}        // wakes queueLoop
	asks        map[string]string    // slug -> hunk id awaiting an answer
	tabs        []Tab
	errors      map[int][]ConsoleError // port -> recent errors
	consoleRate map[int]consoleWindow  // port -> errors taken this minute (http.go, under mu)
	out         map[string]*outState
	progress    map[string][]Step
	stop        chan struct{}
	stopOnce    sync.Once
	killAgents  atomic.Bool // daemon.stop {kill_agents}: also stop the tmux server
	handlers    map[string]func(json.RawMessage) (any, error)
	// callerHandlers are the methods that need to know who called
	// (caller.go); each is in handlers too, called as a person there.
	callerHandlers map[string]func(*Caller, json.RawMessage) (any, error)
	// peerPID tells a connection's process (caller.go); tests swap it.
	peerPID  func(net.Conn) int
	changes  *changeLog                // what wait waits for (wait.go)
	testHook func(ev string, data any) // observes events in tests
	// portBusy says whether a session port is taken (AllocPort); nil is
	// portBusy, which binds the port. Tests swap in one that does not bind
	// (an agent's sandbox refuses every bind).
	portBusy   func(int) bool
	graphicsOK bool         // the attached TUI's terminal speaks Kitty graphics
	paneW      int          // the TUI's agent pane size (last session.resize "*"),
	paneH      int          // used when a client spawns without knowing it (CLI)
	preview    *previewer   // in-terminal browser preview (preview.go)
	cf         conflictScan // conflict forecast (conflicts.go)
	clean      cleanupCache // git readings of cleanup.list (cleanup.go)

	prMu        sync.Mutex           // serializes PR summary updates
	prFetched   map[string]time.Time // slug -> last PR fetch (under mu)
	prPolling   atomic.Bool          // watchPRStatus is running
	finishing   sync.Map             // slug -> chan closed when finishLand or rm of it ends (holdFinishing)
	sendLocks   sync.Map             // slug -> *sync.Mutex: one session.send at a time (sessions.go)
	interrupted interrupts           // when each agent was last interrupted (interrupt.go)
	fileLists   sync.Map             // slug -> *fileListing: the last session.files listing (sessionchat.go)
	promptLocks sync.Map             // slug -> *sync.Mutex: one snapshotPrompt at a time (hooks.go)
	stopped     sync.Map             // slug -> stoppedEntry: impl of a stopped branch, kept a little (webinbox.go's implStopped)
	tests       testRuns             // [hooks] test runs (hooks.go)

	catch      *errcatch.Store              // errors offered as cards (errcatch.go)
	devScan    map[string]*errcatch.Scanner // slug -> dev window scanner (output loop only)
	devFlushAt time.Time

	locateMiss map[string]time.Time // repo-ids knownRepos could not locate (repos.go), under mu

	issueCache map[string]issueCacheEntry // issues.list / issues.view answers (issues.go)

	// issue watch mode (watch.go)
	watchGH     watchGitHub          // nil: gh (tests swap it)
	watching    atomic.Bool          // watchTick is running
	watchPolled map[string]time.Time // repo-id -> last round (under mu)
	// repoConf is repos/*.toml as checkRepoConfigs saw it last
	// (repoconf.go; tickLoop's goroutine only)
	repoConf string

	// the inbox (inbox.go)
	inboxMu      sync.Mutex           // reads and writes of an item, one at a time
	ledgerMu     sync.Mutex           // changes of a ledger entry, one at a time (ledger.go)
	usageMu      sync.Mutex           // one count of transcript usage at a time (stats.go)
	inboxDeliver sync.Map             // asker -> *sync.Mutex: one delivery at a time
	inboxTick    atomic.Bool          // deliverAllInbox is running
	typedAt      map[string]time.Time // slug -> a person last typed into its agent window (under mu)
	deliv        deliverState         // tapi's delivery (deliver.go), under mu
	ghRepos      sync.Map             // repo dir -> ghRepoInfo
	mergeTick    atomic.Bool          // checkMerges is running (merge.go)
	mergeRuns    sync.Map             // slug -> state.MergeRun: pekoed's latest merge on a person's answer (mergerun.go)
	merging      sync.WaitGroup       // runMerge goroutines (mergerun.go); tests wait for them before cleaning up
	stopping     atomic.Int32         // Stop hooks being handled (onStop); tests wait for none
	landFetches  sync.WaitGroup       // fetches of the base after a land (refreshBaseAfterLand); tests wait for them before cleaning up
	hooking      atomic.Int32         // session.event calls being handled (hEvent); shutdown waits for them
	gitw         gitWatches           // .git/hooks and config around the hooks (gitwatch.go)
	voice        *voiceHub            // pekoe voice (voice.go)
}

func New() (*Daemon, error) {
	if err := paths.Ensure(paths.DataDir(), paths.ConfigDir(), paths.ReposConfigDir(), paths.NvimDir(), paths.GUIDir()); err != nil {
		return nil, err
	}
	// files written by versions that used 0644 / 0755
	for _, dir := range []string{paths.DataDir(), paths.ConfigDir()} {
		if err := paths.Tighten(dir); err != nil {
			log.Printf("permissions of %s: %v", dir, err)
		}
	}
	g, raw, err := config.ReadGlobal()
	if err != nil {
		return nil, err
	}
	// before state.db is opened and restored: a second pekoed must never
	// read or write it (issue #42)
	lock, err := acquireLock()
	if err != nil {
		return nil, err
	}
	db, err := state.Open(paths.StateDB())
	if err != nil {
		lock.Close()
		return nil, err
	}
	clearGUIPages() // their tokens were the last pekoed's
	humanToken, err := loadOrCreateHumanToken()
	if err != nil {
		db.Close()
		lock.Close()
		return nil, fmt.Errorf("human token: %w", err)
	}
	d := &Daemon{
		DB: db, Global: g, started: g, cfgRaw: raw, lock: lock, authKey: takeAuthKeyEnv(), humanToken: humanToken,
		sbx:         sandbox.New(sandbox.DefaultPolicy(g.Web.StateDir), g.Sandbox.On()),
		Eng:         newTmux(),
		sessions:    map[string]*state.Session{},
		conns:       map[*conn]bool{},
		cancels:     map[string]*creation{},
		queueKick:   make(chan struct{}, 1),
		asks:        map[string]string{},
		errors:      map[int][]ConsoleError{},
		out:         map[string]*outState{},
		progress:    map[string][]Step{},
		stop:        make(chan struct{}),
		prFetched:   map[string]time.Time{},
		watchPolled: map[string]time.Time{},
		repoConf:    repoConfFingerprint(),
		catch:       errcatch.NewStore(),
		devScan:     map[string]*errcatch.Scanner{},
		tapi:        newTapiState(),
		peerPID:     peerPID,
		changes:     newChangeLog(),
		typedAt:     map[string]time.Time{},
	}
	d.voice = newVoiceHub(d)
	d.registerHandlers()
	return d, nil
}

func newTmux() *engine.Tmux {
	t := engine.NewTmux(paths.TmuxSocketName())
	t.PidFile = paths.TmuxPidFile(t.Socket)
	return t
}

// Run serves until Stop is called.
func (d *Daemon) Run() error {
	if err := d.Eng.Start(); err != nil {
		return fmt.Errorf("terminal engine: %w", err)
	}
	// every git pekoed runs, too: the repository's config and attributes
	// (and a repository an agent made and passed to pekoe new --repo) can
	// make git run commands (gitx/guard.go)
	gitx.SetSandbox(d.sbx.Wrap)
	defer gitx.SetSandbox(nil)
	if !d.sbx.Enabled {
		log.Printf("sandbox: off ([sandbox] enable = false): hooks, the gatekeeper and git run the worktree's code without one")
	} else if err := d.sbx.Check(); err != nil {
		log.Printf("sandbox: %v", err)
	} else {
		log.Printf("sandbox: %s", d.sbx.Mechanism())
	}
	sock := paths.Socket()
	// The lock (New) rules out a second pekoed on this data directory; this
	// catches one on another data directory that shares $PEKOE_SOCK.
	if socketServes() {
		d.releaseLock()
		return ErrAlreadyRunning
	}
	_ = os.Remove(sock)
	_ = os.MkdirAll(filepath.Dir(sock), paths.DirPerm)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		d.releaseLock()
		return err
	}
	// Closing a UnixListener unlinks its path without checking whose file
	// is there now; shutdown removes it only while it is still ours.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	d.sockID, _ = statID(sock)
	_ = os.Chmod(sock, 0o600)
	d.ln = ln
	_ = os.WriteFile(paths.PidFile(), []byte(fmt.Sprint(os.Getpid())), paths.FilePerm)

	d.restore()
	d.voice.apply(d.cfg()) // off unless [voice] enable = true (voice.go)
	go d.queueLoop()       // queued sessions start as slots free up (queue.go)
	d.kickQueue()
	go d.outputLoop()
	go d.tickLoop()
	d.listenHTTP()
	d.startWeb() // no-op (tsnet untouched) unless [web] enable = true
	log.Printf("pekoed %s listening on %s", Version, sock)

	go func() {
		<-d.stop
		ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			select {
			case <-d.stop:
				d.shutdown()
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			d.shutdown()
			return err
		}
		go d.serve(c)
	}
}

func (d *Daemon) Stop() { d.stopOnce.Do(func() { close(d.stop) }) }

func (d *Daemon) shutdown() {
	d.voice.close()
	d.stopWeb()
	d.stopGUI()
	if d.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		d.httpSrv.Shutdown(ctx)
		cancel()
	}
	d.waitHooks(hookDrain)   // before the engine and state.db go
	d.Eng.Close()            // agents keep running inside tmux …
	if d.killAgents.Load() { // … unless asked to end them (sandboxes)
		if err := d.Eng.KillServer(); err != nil {
			log.Printf("kill agents: %v", err)
		}
	}
	d.DB.Close()
	// Only what is still ours: a stale path must not take down the socket
	// or pid file of a daemon that started meanwhile (issue #42).
	if d.sockID != (fileID{}) {
		removeIfOwned(paths.Socket(), d.sockID)
	}
	removePidFileIfOwned()
	d.releaseLock() // last: the next pekoed may start from here on
}

// hookDrain bounds how long shutdown waits for the hooks it is handling:
// a Stop's onStop reads the transcript for up to 2 s (stopMessage).
const hookDrain = 3 * time.Second

// waitHooks waits up to max for the hooks being handled (hEvent, onStop)
// to finish, so that a Stop that came in just before the socket closed
// still reaches state.db. Hooks that come later find no pekoed and are
// lost; restore has those sessions re-read from the screen (markRecheck).
func (d *Daemon) waitHooks(max time.Duration) {
	for end := time.Now().Add(max); d.hooking.Load() > 0 || d.stopping.Load() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			log.Printf("shutdown: hooks still being handled after %v", max)
			return
		}
	}
}

func (d *Daemon) releaseLock() {
	if d.lock != nil {
		d.lock.Close()
		d.lock = nil
	}
}

func (d *Daemon) serve(nc net.Conn) {
	c := newConn(nc)
	pr := &peer{pid: d.peerPID(nc), find: d.windowOf}
	d.mu.Lock()
	d.conns[c] = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.conns, c)
		d.mu.Unlock()
		c.shut()
	}()
	sc := bufio.NewScanner(nc)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			c.send(Response{Error: "bad request: " + err.Error()})
			continue
		}
		if req.Method == "subscribe" {
			var p struct {
				Events []string `json:"events"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if len(p.Events) == 0 {
				p.Events = []string{"*"}
			}
			human := d.isHuman(req.Token)
			c.mu.Lock()
			c.subs = append(c.subs, p.Events...)
			c.human = c.human || human
			c.mu.Unlock()
			c.send(Response{ID: req.ID, Result: nil})
			continue
		}
		// Long operations must not block the connection's other requests.
		who := &Caller{human: d.isHuman(req.Token), Claimed: req.Session, Via: viaSocket, peer: pr, done: c.done}
		go func(req Request) {
			if err := d.authorize(req, who); err != nil {
				d.noteTapiAsk(who, req.Method, req.Params) // a refused ask is still one (ledger.go)
				c.send(Response{ID: req.ID, Error: err.Error()})
				return
			}
			res, err := d.call(req.Method, req.Params, who)
			r := Response{ID: req.ID, Result: res}
			if err != nil {
				r.Error = err.Error()
				r.Result = nil
			}
			c.send(r)
		}(req)
	}
}

// Call dispatches one API method (also used in-process by tests).
func (d *Daemon) Call(method string, params json.RawMessage) (any, error) {
	return d.call(method, params, humanCaller(""))
}

// CallAs is Call on behalf of who (the Web UI says it is the web).
func (d *Daemon) CallAs(who *Caller, method string, params json.RawMessage) (any, error) {
	return d.call(method, params, who)
}

// call dispatches a request from who; a caller without the human token
// got here through authorize.
func (d *Daemon) call(method string, params json.RawMessage, who *Caller) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic in %s: %v", method, r)
			err = fmt.Errorf("internal error in %s: %v", method, r)
		}
	}()
	h, ok := d.handlers[method]
	if !ok {
		return nil, fmt.Errorf("unknown method: %s", method)
	}
	agent := !who.Human()
	d.noteTapiAsk(who, method, params) // ledger.go: tapi's turn works on a request
	switch {
	case agent && method == "land":
		h = bind(d.hAgentLand)
	case agent && method == "worktree.rm":
		h = bind(d.hAgentRm)
	case agent && method == "conflicts.list":
		h = bind(d.hAgentConflicts)
	case agent && method == "cleanup.list":
		h = bind(d.hAgentCleanup)
	case agent && method == "dev.toggle":
		h = bind(func(p slugP) (any, error) { return d.hAgentDevToggle(who, p) })
	case agent && method == "dev.log":
		h = bind(func(p devLogP) (any, error) { return d.hAgentDevLog(who, p) })
	}
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	if params, err = d.normalizeSlugParam(params); err != nil {
		return nil, err
	}
	if ch, ok := d.callerHandlers[method]; ok {
		return ch(who, params)
	}
	return h(params)
}

func (d *Daemon) emit(ev string, data any) {
	if d.testHook != nil {
		d.testHook(ev, data)
	}
	d.voiceEmitted(ev, data)
	if ev == "inbox.updated" {
		// Tapi.inbox_open may have changed
		defer d.emit("tapi.updated", d.tapiView())
	}
	if s, ok := data.(*state.Session); ok && ev == "session.removed" && s != nil {
		d.changes.forget(s.Slug)
		d.changes.add(Change{Kind: kindRemoved, Slug: s.Slug, Summary: s.Slug + ": removed", parent: s.Parent, parentBorn: s.ParentBorn})
	}
	d.mu.Lock()
	cs := make([]*conn, 0, len(d.conns))
	for c := range d.conns {
		cs = append(cs, c)
	}
	d.mu.Unlock()
	var line []byte
	for _, c := range cs {
		if !c.wants(ev) {
			continue
		}
		if line == nil {
			b, err := json.Marshal(Event{Event: ev, Data: data})
			if err != nil {
				return
			}
			line = append(b, '\n')
		}
		c.event(line)
	}
}

// bind decodes params into T and calls f.
func bind[T any](f func(T) (any, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var p T
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return f(p)
	}
}

type slugP struct {
	Slug string `json:"slug"`
}

func (d *Daemon) registerHandlers() {
	d.handlers = map[string]func(json.RawMessage) (any, error){
		"daemon.status": func(json.RawMessage) (any, error) {
			d.mu.Lock()
			n := len(d.sessions)
			d.mu.Unlock()
			h := d.httpState()
			st := map[string]any{"pid": os.Getpid(), "version": Version, "sessions": n, "http_port": h.port, "socket": paths.Socket()}
			if h.port == 0 {
				st["http_error"] = h.why() // the extension cannot reach this pekoed
			}
			if r := d.configRestart(); len(r) > 0 {
				st["config_restart"] = r // config.toml changed these: they wait for a restart
			}
			return st, nil
		},
		"daemon.stop": func(raw json.RawMessage) (any, error) {
			var p struct {
				KillAgents bool `json:"kill_agents"`
			}
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &p)
			}
			if p.KillAgents {
				d.killAgents.Store(true)
				// the dev hooks go with the tmux server: their dev_stop
				// first, before the caller starts waiting for pekoed to exit
				d.stopAllDevs()
			}
			go func() { time.Sleep(100 * time.Millisecond); d.Stop() }()
			return nil, nil
		},
		"ext.info": func(json.RawMessage) (any, error) {
			h := d.httpState()
			if h.port == 0 {
				return nil, fmt.Errorf("ext.info: pekoed is not listening for the extension (%s); free the port or set another [http] port in config.toml, then restart pekoed", h.why())
			}
			return map[string]any{"port": h.port, "token": d.token}, nil
		},
		"gui.open":   func(json.RawMessage) (any, error) { return d.hGUIOpen() },
		"gui.status": func(json.RawMessage) (any, error) { return d.hGUIStatus() },
		"gui.revoke": func(json.RawMessage) (any, error) { return d.hGUIRevoke() },
		"gui.stop":   func(json.RawMessage) (any, error) { return d.hGUIStop() },
		"web.status": func(json.RawMessage) (any, error) {
			st := d.web.get()
			st.Built = webBuilt
			if st.State == "" {
				st.State = "off"
			}
			return st, nil
		},
		"repo.list":      bind(d.hRepoList),
		"repo.resolve":   bind(d.hRepoResolve),
		"repo.forget":    bind(d.hRepoForget),
		"session.list":   bind(d.hList),
		"session.get":    bind(d.hGet),
		"session.cancel": bind(d.hCancel),
		"session.open":   bind(d.hOpen),
		"session.adopt":  bind(d.hAdopt),
		"session.keys": bind(func(p keysP) (any, error) {
			if win(p.Window) == engine.WinAgent {
				d.noteTyped(p.Slug)
			}
			return d.hKeys(p)
		}),
		"session.answer":     bind(d.hAnswer),
		"session.interrupt":  bind(d.hInterrupt),
		"session.transcript": bind(d.hSessionTranscript),
		"session.commands":   bind(d.hSessionCommands),
		"session.files":      bind(d.hSessionFiles),
		"session.panel":      bind(d.hSessionPanel),
		"session.screen":     bind(d.hScreen),
		"session.resize":     bind(d.hResize),
		"session.seen":       bind(d.hSeen),
		"session.kill":       bind(d.hKill),
		"session.restart":    bind(d.hRestart),
		"session.undo":       bind(d.hUndo),
		"session.progress": bind(func(p slugP) (any, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			return map[string]any{"slug": p.Slug, "steps": d.progress[p.Slug]}, nil
		}),
		"attention.next":        bind(d.hAttentionNext),
		"review.next":           bind(d.hReviewNext),
		"worktree.list":         bind(d.hWorktreeList),
		"worktree.rm":           bind(d.hRm),
		"land":                  bind(d.hLand),
		"dev.toggle":            bind(d.hDevToggle),
		"dev.log":               bind(d.hDevLog),
		"run.start":             bind(d.hRunStart),
		"run.close":             bind(d.hRunClose),
		"changes":               bind(d.hChanges),
		"changes.diff":          bind(d.hChangesDiff),
		"conflicts.list":        bind(d.hConflicts),
		"conflicts.log":         bind(d.hConflictsLog),
		"cleanup.list":          bind(d.hCleanup),
		"review.start":          bind(d.hReviewStart),
		"review.end":            bind(d.hReviewEnd),
		"review.files":          bind(d.hReviewFiles),
		"review.approve":        bind(func(p hunkP) (any, error) { return d.setHunk(p, "approved") }),
		"review.unapprove":      bind(func(p hunkP) (any, error) { return d.setHunk(p, "") }),
		"review.reject":         bind(d.hReject),
		"review.comment":        bind(d.hComment),
		"review.comment.delete": bind(d.hCommentDelete),
		"review.ask":            bind(d.hAsk),
		"review.flush":          bind(d.hFlush),
		"review.risks":          bind(func(p slugP) (any, error) { return d.DB.Risks(p.Slug) }),
		"review.pr":             bind(d.hReviewPR),
		"pr.view":               bind(d.hPRView),
		"pr.seen":               bind(d.hPRSeen),
		"pr.failed_log":         bind(d.hFailedLog),
		"merge.check":           bind(d.hMergeCheck),
		"stats":                 bind(d.hStats),
		"config.show":           d.hConfigShow,
		"pick.list":             bind(d.hPickList),
		"pick.send":             bind(d.hPickSend),
		"pick.discard":          bind(d.hPickDiscard),
		"browser.tabs":          func(json.RawMessage) (any, error) { return d.browserTabs(), nil },
		"browser.send_errors":   bind(d.hSendErrors),
		"error.list":            bind(d.hErrorList),
		"error.get":             bind(d.hErrorGet),
		"error.send":            bind(d.hErrorSend),
		"error.ignore":          bind(d.hErrorIgnore),
		"editor.open":           bind(d.hEditorOpen),
		"init.detect":           bind(d.hInitDetect),
		"init.write":            bind(d.hInitWrite),
		"review.surface":        bind(d.hReviewSurface),
		"window.kill":           bind(d.hWindowKill),
		"term.caps":             bind(d.hTermCaps),
		"issues.list":           bind(d.hIssuesList),
		"issues.view":           bind(d.hIssuesView),
		"tapi.get":              func(json.RawMessage) (any, error) { return d.tapiView(), nil },
		"tapi.open":             bind(d.hTapiOpen),
		"tapi.restart":          bind(d.hTapiRestart),
		"tapi.reset":            bind(d.hTapiReset),
		"tapi.screen":           bind(d.hTapiScreen),
		"tapi.transcript":       bind(d.hTapiTranscript),
		"tapi.send":             bind(func(p tapiSendP) (any, error) { d.noteTyped(TapiSlug); return d.hTapiSend(p) }),
		"tapi.keys":             bind(func(p keysP) (any, error) { d.noteTyped(TapiSlug); return d.hTapiKeys(p) }),
		"tapi.resize":           bind(d.hTapiResize),
		"tapi.answer":           bind(d.hTapiAnswer),
		"tapi.interrupt":        bind(d.hTapiInterrupt),
		"tapi.deliver_pause":    bind(d.hTapiDeliverPause),
		"ledger.reopen":         bind(d.hLedgerReopen),
		"ledger.delete":         bind(d.hLedgerDelete),
		"tips.next":             bind(d.hTipsNext),
		"tips.prefix":           bind(d.hTipsPrefix),
	}
	for k, h := range d.previewHandlers() {
		d.handlers[k] = h
	}
	d.handlers["voice.status"] = func(json.RawMessage) (any, error) { return d.voice.status(), nil }
	d.handlers["voice.mute"] = bind(d.voice.hMute)
	d.handlers["voice.mode"] = bind(d.voice.hMode)
	d.handlers["voice.stop"] = func(json.RawMessage) (any, error) { return d.voice.hStop() }
	d.handlers["voice.say"] = bind(d.voice.hSay)
	d.handlers["voice.log"] = bind(d.voice.hLog)
	d.handlers["voice.backends"] = func(json.RawMessage) (any, error) { return d.voice.hBackends() }
	d.callerHandlers = map[string]func(*Caller, json.RawMessage) (any, error){
		"session.new":    bindAs(d.hNewAs),
		"session.send":   bindAs(d.hSendAs),
		"session.event":  bindAs(d.hEventAs),
		"report.post":    bindAs(d.hReportPost),
		"report.list":    bindAs(d.hReportList),
		"wait":           bindAs(d.hWait),
		"send.log":       bindAs(d.hSendLog),
		"inbox.post":     bindAs(d.hInboxPost),
		"inbox.list":     bindAs(d.hInboxList),
		"inbox.get":      bindAs(d.hInboxGet),
		"inbox.withdraw": bindAs(d.hInboxWithdraw),
		"inbox.answer":   bindAs(d.hInboxAnswer),
		"inbox.dismiss":  bindAs(d.hInboxDismiss),
		"ledger.list":    bindAs(d.hLedgerList),
		"ledger.close":   bindAs(d.hLedgerClose),
		"ledger.link":    bindAs(d.hLedgerLink),
		"ledger.keep":    bindAs(d.hLedgerKeep),
		"voice.focus":    bindAs(d.voice.hFocus),
		"style.get":      bindAs(d.hStyleGet),
	}
	for k, h := range d.callerHandlers {
		h := h
		d.handlers[k] = func(raw json.RawMessage) (any, error) { return h(humanCaller(""), raw) }
	}
}

// bindAs is bind for a handler that needs its caller.
func bindAs[T any](f func(*Caller, T) (any, error)) func(*Caller, json.RawMessage) (any, error) {
	return func(who *Caller, raw json.RawMessage) (any, error) {
		var p T
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return f(who, p)
	}
}
