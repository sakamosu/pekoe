package daemon

// Conflict forecast: open sessions of the same repository that touch the
// same files are told so before they collide at land time. What a session
// touches is its change set from base (committed + uncommitted + untracked)
// plus the file its pending Edit/Write is about to change. Pairs whose
// committed contents overlap are test-merged with git merge-tree, which
// touches no worktree, index or ref, to tell "auto-merges" from "conflicts".
//
// For reference only (Peer Awareness, stage 0), the scan also finds what a
// session read that changed elsewhere: files it read (the Read tool, and
// files a Bash command line named to cat, sed -n, grep …; seen by
// PostToolUse) that another open session changes, and files it read or
// changes that its base changed since it branched (the base moved). These
// go on Session.Stale and on conflicts.list with reads, never on Overlaps,
// the ⚠N or merge evidence. Each relation is recorded once in peer_log,
// and so is each chance for one (peer_chances): two sessions of a
// repository open at once, a base moving under an open session. The read
// sets are kept in peer_reads too, so a restart does not lose them.

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pekoe/internal/gitx"
	"pekoe/internal/state"
)

// ConflictPair is one entry of conflicts.list.
type ConflictPair struct {
	RepoID        string   `json:"repo_id"`
	A             string   `json:"a"`
	B             string   `json:"b"`
	Status        string   `json:"status"` // overlap (auto-merges) | conflict; with reads also read | base
	Files         []string `json:"files"`  // touched by both; read: A read, B changes (A does not); base: A read, the base changed (A does not)
	ConflictFiles []string `json:"conflict_files,omitempty"`
	// Changed (base only): files A changes that the base changed too
	Changed []string `json:"changed,omitempty"`
}

// Status of the relations conflicts.list adds with reads. They have a
// direction: A is the session that read, B the session that changes the
// files (read) or the name of A's base (base).
const (
	statusRead = "read"
	statusBase = "base"
)

type mergeResult struct {
	clean     bool
	conflicts []string
}

// conflictScan is the scanner's state. mu serializes scans; changed is read
// by hooks (PreToolUse) and guarded by Daemon.mu.
type conflictScan struct {
	mu       sync.Mutex
	running  atomic.Bool
	lastKick atomic.Int64
	merges   map[string]mergeResult // "<head a> <head b>" -> merge-tree result
	pairs    []ConflictPair
	scanned  time.Time                  // when pairs was computed (under mu)
	changed  map[string]map[string]bool // slug -> changed files at the last scan (under Daemon.mu)

	read     map[string]map[string]bool // slug -> files it read (Read, Bash), relative to its worktree (under Daemon.mu; peer_reads keeps it across restarts)
	readFull map[string]bool            // slug -> its read set reached maxReads, said once in the log (under Daemon.mu)
	rels     []ConflictPair             // read and base relations of the last scan (under mu)
	moved    map[string][]string        // "<merge-base> <base tip>" -> files the base changed between (under mu)
	logged   map[string]bool            // relations peer_log and chances peer_chances have (under mu): no insert again
}

// maxReads bounds a session's read set: past it, reads are not added.
const maxReads = 2000

type touchSet struct {
	s         *state.Session
	head      string
	changed   map[string]bool // vs base, committed + uncommitted
	committed map[string]bool // base..HEAD
	pending   string          // PendingTool.Touches
	read      map[string]bool // files it read (a copy of conflictScan.read)
	baseName  string          // the base's name, for Peer of a base relation
	moved     map[string]bool // files the base changed since the session branched (merge-base..base tip)
	tip       string          // the base's tip when it moved since the session branched, else ""
}

func (t *touchSet) touches(p string) bool { return t.changed[p] || (t.pending != "" && t.pending == p) }

// forecastable: landed and stopped sessions are out of the race; creating
// ones have no worktree yet.
func forecastable(s *state.Session) bool {
	return s.State != state.Landed && s.State != state.Creating && s.State != state.Queued && !s.Stopped && s.Path != ""
}

func toSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func (d *Daemon) touchSetOf(s *state.Session, read map[string]bool) *touchSet {
	// baseCommit(s, 0), with the base's ref kept for the moved base: one
	// merge-base per session and scan
	ref, base, name, ok := baseRef(s)
	if !ok {
		base, _ = noBase(s)
	}
	changed, err := gitx.ChangedFiles(s.Path, base)
	if err != nil {
		return nil
	}
	t := &touchSet{s: s, changed: toSet(changed), committed: map[string]bool{}, read: read}
	if ok {
		t.baseName = name
		if tip, err := gitx.RevParse(s.Path, ref); err == nil && tip != base {
			t.tip = tip
			t.moved = toSet(d.baseMoved(s.Path, base, tip))
		}
	}
	if head, err := gitx.RevParse(s.Path, "HEAD"); err == nil {
		t.head = head
		if names, err := gitx.DiffNames(s.Path, base, head); err == nil {
			t.committed = toSet(names)
		}
	}
	if s.PendingTool != nil && s.PendingTool.Touches != "" && !strings.HasPrefix(s.PendingTool.Touches, "/") {
		t.pending = s.PendingTool.Touches
	}
	return t
}

// merge test-merges two heads, cached by the pair of commits.
func (d *Daemon) merge(dir, a, b string) (mergeResult, bool) {
	if a > b {
		a, b = b, a
	}
	key := a + " " + b
	if r, ok := d.cf.merges[key]; ok {
		return r, true
	}
	clean, files, err := gitx.MergeTree(dir, a, b)
	if err != nil {
		return mergeResult{}, false // old git or broken refs: overlap only
	}
	if d.cf.merges == nil || len(d.cf.merges) > 512 {
		d.cf.merges = map[string]mergeResult{}
	}
	r := mergeResult{clean: clean, conflicts: files}
	d.cf.merges[key] = r
	return r, true
}

// baseMoved lists the files the base changed from mb to tip, cached by the
// pair of commits: a base that did not move runs no git. Caller holds
// d.cf.mu.
func (d *Daemon) baseMoved(dir, mb, tip string) []string {
	key := mb + " " + tip
	if fs, ok := d.cf.moved[key]; ok {
		return fs
	}
	fs, err := gitx.DiffNames(dir, mb, tip)
	if err != nil {
		return nil
	}
	if d.cf.moved == nil || len(d.cf.moved) > 512 {
		d.cf.moved = map[string][]string{}
	}
	d.cf.moved[key] = fs
	return fs
}

// readPair is what a read that b changes: the files a read and b changes,
// leaving out the ones a touches itself (those are an overlap). nil when
// none.
func readPair(a, b *touchSet) *ConflictPair {
	var files []string
	for p := range a.read {
		if b.changed[p] && !a.touches(p) {
			files = append(files, p)
		}
	}
	if len(files) == 0 {
		return nil
	}
	sort.Strings(files)
	return &ConflictPair{RepoID: a.s.RepoID, A: a.s.Slug, B: b.s.Slug, Status: statusRead, Files: files}
}

// basePair is what the base changed under a since a branched: files a read
// (and does not change) and files a changes. nil when none.
func basePair(a *touchSet) *ConflictPair {
	if len(a.moved) == 0 {
		return nil
	}
	var read, changed []string
	for p := range a.read {
		if a.moved[p] && !a.changed[p] {
			read = append(read, p)
		}
	}
	for p := range a.changed {
		if a.moved[p] {
			changed = append(changed, p)
		}
	}
	if len(read) == 0 && len(changed) == 0 {
		return nil
	}
	sort.Strings(read)
	sort.Strings(changed)
	return &ConflictPair{RepoID: a.s.RepoID, A: a.s.Slug, B: a.baseName, Status: statusBase, Files: read, Changed: changed}
}

func pairOf(a, b *touchSet, d *Daemon) *ConflictPair {
	var files, both []string
	for p := range a.changed {
		if b.touches(p) {
			files = append(files, p)
		}
		if a.committed[p] && b.committed[p] {
			both = append(both, p)
		}
	}
	if a.pending != "" && !a.changed[a.pending] && b.touches(a.pending) {
		files = append(files, a.pending)
	}
	if len(files) == 0 {
		return nil
	}
	sort.Strings(files)
	cp := &ConflictPair{RepoID: a.s.RepoID, A: a.s.Slug, B: b.s.Slug, Status: "overlap", Files: files}
	// only committed contents are test-merged; uncommitted work is overlap only
	if len(both) > 0 && a.head != "" && b.head != "" && a.head != b.head {
		dir := a.s.RepoDir
		if dir == "" {
			dir = a.s.Path
		}
		if r, ok := d.merge(dir, a.head, b.head); ok && !r.clean {
			cp.Status = "conflict"
			cp.ConflictFiles = r.conflicts
		}
	}
	return cp
}

// scanConflicts recomputes every pair, stores the forecast on the sessions
// (session.updated only for those whose forecast changed) and returns the
// pairs of repoID ("" for all).
func (d *Daemon) scanConflicts(repoID string) []ConflictPair {
	d.cf.mu.Lock()
	defer d.cf.mu.Unlock()
	return d.scanConflictsLocked(repoID)
}

// scanConflictsLocked is scanConflicts with d.cf.mu held.
func (d *Daemon) scanConflictsLocked(repoID string) []ConflictPair {
	d.mu.Lock()
	var open []*state.Session
	var out []string // out of the race but still carrying a forecast
	reads := map[string]map[string]bool{}
	for _, s := range d.sessions {
		if forecastable(s) {
			c := *s
			open = append(open, &c)
			reads[s.Slug] = maps.Clone(d.cf.read[s.Slug])
		} else if len(s.Overlaps) > 0 || len(s.Stale) > 0 || (s.PendingTool != nil && len(s.PendingTool.AlsoIn) > 0) {
			out = append(out, s.Slug)
		}
	}
	d.mu.Unlock()
	sort.Slice(open, func(i, j int) bool { return open[i].Slug < open[j].Slug })

	sets := map[string]*touchSet{}
	changed := map[string]map[string]bool{}
	for _, s := range open {
		if t := d.touchSetOf(s, reads[s.Slug]); t != nil {
			sets[s.Slug] = t
			changed[s.Slug] = t.changed
		}
	}
	var pairs, rels []ConflictPair
	var chances []state.PeerChance
	stale := map[string][]state.StaleRead{}
	for i, a := range open {
		for _, b := range open[i+1:] {
			ta, tb := sets[a.Slug], sets[b.Slug]
			if ta == nil || tb == nil || a.RepoID != b.RepoID {
				continue
			}
			// open at once: a chance for a read relation either way
			chances = append(chances, state.PeerChance{RepoID: a.RepoID, Kind: state.ChancePair, A: a.Slug, ABorn: state.Born(a), B: b.Slug, BBorn: state.Born(b)})
			if cp := pairOf(ta, tb, d); cp != nil {
				pairs = append(pairs, *cp)
			}
		}
		// what a read that changed elsewhere: every other session (both
		// ways round, unlike the pairs above), then its base
		ta := sets[a.Slug]
		if ta == nil {
			continue
		}
		for _, b := range open {
			tb := sets[b.Slug]
			if tb == nil || b.Slug == a.Slug || a.RepoID != b.RepoID {
				continue
			}
			if rp := readPair(ta, tb); rp != nil {
				rels = append(rels, *rp)
				stale[a.Slug] = append(stale[a.Slug], state.StaleRead{Kind: "session", Peer: b.Slug, Files: rp.Files})
			}
		}
		if ta.tip != "" {
			chances = append(chances, state.PeerChance{RepoID: a.RepoID, Kind: state.ChanceBaseMoved, A: a.Slug, ABorn: state.Born(a), B: ta.baseName, BBorn: ta.tip})
		}
		if bp := basePair(ta); bp != nil {
			rels = append(rels, *bp)
			stale[a.Slug] = append(stale[a.Slug], state.StaleRead{Kind: "base", Peer: bp.B, Files: bp.Files, Changed: bp.Changed})
		}
	}
	d.cf.pairs = pairs
	d.cf.rels = rels
	d.cf.scanned = time.Now()
	d.logRelations(open, pairs, rels)
	d.logChances(chances)

	per := map[string][]state.Overlap{}
	for _, p := range pairs {
		o := state.Overlap{Files: p.Files, Conflict: p.Status == "conflict", ConflictFiles: p.ConflictFiles}
		oa, ob := o, o
		oa.Slug, ob.Slug = p.B, p.A
		per[p.A] = append(per[p.A], oa)
		per[p.B] = append(per[p.B], ob)
	}
	for _, ovs := range per {
		sort.SliceStable(ovs, func(i, j int) bool {
			if ovs[i].Conflict != ovs[j].Conflict {
				return ovs[i].Conflict
			}
			return ovs[i].Slug < ovs[j].Slug
		})
	}

	d.mu.Lock()
	d.cf.changed = changed
	type change struct {
		slug   string
		ovs    []state.Overlap
		stale  []state.StaleRead
		alsoIn []string
	}
	var updates []change
	for _, s := range open {
		cur := d.sessions[s.Slug]
		if cur == nil {
			continue
		}
		var also []string
		if cur.PendingTool != nil {
			also = d.alsoChangedLocked(cur, cur.PendingTool.Touches)
		}
		if !overlapsEqual(cur.Overlaps, per[s.Slug]) || !staleEqual(cur.Stale, stale[s.Slug]) ||
			(cur.PendingTool != nil && !slices.Equal(cur.PendingTool.AlsoIn, also)) {
			updates = append(updates, change{s.Slug, per[s.Slug], stale[s.Slug], also})
		}
	}
	d.mu.Unlock()
	for _, c := range updates {
		d.update(c.slug, func(x *state.Session) {
			x.Overlaps = c.ovs
			x.Stale = c.stale
			if x.PendingTool != nil {
				t := *x.PendingTool // copy: snapshots share the pointer
				t.AlsoIn = c.alsoIn
				x.PendingTool = &t
			}
		})
	}
	for _, slug := range out {
		d.update(slug, func(x *state.Session) {
			x.Overlaps = nil
			x.Stale = nil
			if x.PendingTool != nil {
				t := *x.PendingTool
				t.AlsoIn = nil
				x.PendingTool = &t
			}
		})
	}

	return pairsOf(pairs, repoID)
}

// pairsOf filters pairs to repoID ("" for all), never nil.
func pairsOf(pairs []ConflictPair, repoID string) []ConflictPair {
	out := []ConflictPair{}
	for _, p := range pairs {
		if repoID == "" || p.RepoID == repoID {
			out = append(out, p)
		}
	}
	return out
}

func overlapsEqual(a, b []state.Overlap) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Slug != b[i].Slug || a[i].Conflict != b[i].Conflict ||
			!slices.Equal(a[i].Files, b[i].Files) || !slices.Equal(a[i].ConflictFiles, b[i].ConflictFiles) {
			return false
		}
	}
	return true
}

func staleEqual(a, b []state.StaleRead) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Peer != b[i].Peer ||
			!slices.Equal(a[i].Files, b[i].Files) || !slices.Equal(a[i].Changed, b[i].Changed) {
			return false
		}
	}
	return true
}

// logRelations records in peer_log each relation of this scan the first
// time it shows up: what a session read that another changes or that its
// base changed, what it changes that its base changed, and the files its
// committed changes conflict on (once for each side). Caller holds d.cf.mu.
func (d *Daemon) logRelations(open []*state.Session, pairs, rels []ConflictPair) {
	if d.DB == nil {
		return
	}
	of := map[string]*state.Session{}
	for _, s := range open {
		of[s.Slug] = s
	}
	put := func(kind, reader, peer string, files []string) {
		s := of[reader]
		if s == nil {
			return
		}
		born := state.Born(s)
		for _, f := range files {
			key := strings.Join([]string{reader, born, kind, peer, f}, "\x00")
			if d.cf.logged[key] {
				continue
			}
			if _, err := d.DB.LogPeer(state.PeerRelation{RepoID: s.RepoID, Kind: kind, Reader: reader, ReaderBorn: born, Peer: peer, File: f}); err != nil {
				log.Printf("peer log: %v", err)
				return
			}
			if d.cf.logged == nil || len(d.cf.logged) > 20000 {
				d.cf.logged = map[string]bool{}
			}
			d.cf.logged[key] = true
		}
	}
	for _, p := range pairs {
		if p.Status == "conflict" {
			put(state.PeerConflict, p.A, p.B, p.ConflictFiles)
			put(state.PeerConflict, p.B, p.A, p.ConflictFiles)
		}
	}
	for _, r := range rels {
		switch r.Status {
		case statusRead:
			put(state.PeerReadPeer, r.A, r.B, r.Files)
		case statusBase:
			put(state.PeerReadBase, r.A, r.B, r.Files)
			put(state.PeerWriteBase, r.A, r.B, r.Changed)
		}
	}
}

// logChances records in peer_chances each chance of this scan the first
// time it shows up. Caller holds d.cf.mu.
func (d *Daemon) logChances(chances []state.PeerChance) {
	if d.DB == nil {
		return
	}
	for _, c := range chances {
		key := strings.Join([]string{"chance", c.Kind, c.A, c.ABorn, c.B, c.BBorn}, "\x00")
		if d.cf.logged[key] {
			continue
		}
		if _, err := d.DB.LogChance(c); err != nil {
			log.Printf("peer chances: %v", err)
			return
		}
		if d.cf.logged == nil || len(d.cf.logged) > 20000 {
			d.cf.logged = map[string]bool{}
		}
		d.cf.logged[key] = true
	}
}

// readOf is the file a successful Read read, relative to the worktree
// root: "" for another tool or a path outside the worktree. The key is
// tool_input.file_path (Claude Code's hooks reference; path is tried
// after it, as touches tries notebook_path).
func readOf(name string, input json.RawMessage, root string) string {
	if name != "Read" || root == "" {
		return ""
	}
	var m map[string]any
	_ = json.Unmarshal(input, &m)
	p := ""
	for _, k := range []string{"file_path", "path"} {
		if v, ok := m[k].(string); ok && v != "" {
			p = v
			break
		}
	}
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	rel, err := filepath.Rel(realpath(root), realpath(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// toolReads is the files a successful tool call read, relative to the
// worktree root: the Read tool's file (readOf), or what a Bash command
// line read with cat, sed -n, grep … (bashReads; cwd is the hook's).
func toolReads(name string, input json.RawMessage, cwd, root string) []string {
	switch name {
	case "Read":
		if rel := readOf(name, input, root); rel != "" {
			return []string{rel}
		}
	case "Bash":
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) == nil && in.Command != "" {
			return bashReads(in.Command, cwd, root)
		}
	}
	return nil
}

// noteRead adds the files the session's Read or Bash read (PostToolUse)
// to its read set, up to maxReads files, and the new ones to peer_reads.
// The paths are resolved outside d.mu (realpath and stat read the file
// system); under it, only the map. peer_reads is written after: a row a
// removal raced past is dropped by the next restore (restoreReads).
func (d *Daemon) noteRead(slug, name string, input json.RawMessage, cwd string) {
	d.mu.Lock()
	s := d.sessions[slug]
	root, born := "", ""
	if s != nil {
		root, born = s.Path, state.Born(s)
	}
	d.mu.Unlock()
	rels := toolReads(name, input, cwd, root)
	if len(rels) == 0 {
		return
	}
	added := d.addReads(slug, s, rels)
	if len(added) > 0 && d.DB != nil {
		if err := d.DB.AddReads(slug, born, added); err != nil {
			log.Printf("conflicts: keep %s's reads: %v", slug, err)
		}
	}
}

// addReads adds rels to the read set of slug while it is still s, and
// returns the files that were new.
func (d *Daemon) addReads(slug string, s *state.Session, rels []string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions[slug] != s {
		return nil // removed (or replaced) meanwhile
	}
	var added []string
	m := d.cf.read[slug]
	for _, rel := range rels {
		if m[rel] {
			continue
		}
		if len(m) >= maxReads {
			if !d.cf.readFull[slug] {
				if d.cf.readFull == nil {
					d.cf.readFull = map[string]bool{}
				}
				d.cf.readFull[slug] = true
				log.Printf("conflicts: %s read %d files; later reads are not counted", slug, maxReads)
			}
			return added
		}
		if m == nil {
			if d.cf.read == nil {
				d.cf.read = map[string]map[string]bool{}
			}
			m = map[string]bool{}
			d.cf.read[slug] = m
		}
		m[rel] = true
		added = append(added, rel)
	}
	return added
}

// dropReadsLocked forgets the session's read set (removed or landed) in
// memory; dropKeptReads forgets it in peer_reads. Caller holds d.mu.
func (d *Daemon) dropReadsLocked(slug string) {
	delete(d.cf.read, slug)
	delete(d.cf.readFull, slug)
}

// dropKeptReads forgets the read sets peer_reads keeps under slug.
func (d *Daemon) dropKeptReads(slug string) {
	if d.DB == nil {
		return
	}
	if err := d.DB.DropReads(slug, ""); err != nil {
		log.Printf("conflicts: drop %s's reads: %v", slug, err)
	}
}

// restoreReads loads the read sets the last pekoed kept (peer_reads) into
// the sessions still in the race, and drops the rest: sessions removed,
// landed, or replaced by a newer one of the same name.
func (d *Daemon) restoreReads() {
	rows, err := d.DB.Reads()
	if err != nil {
		log.Printf("restore reads: %v", err)
		return
	}
	type key struct{ slug, born string }
	gone := map[key]bool{}
	d.mu.Lock()
	for _, r := range rows {
		s := d.sessions[r.Slug]
		if s == nil || s.State == state.Landed || state.Born(s) != r.Born {
			gone[key{r.Slug, r.Born}] = true
			continue
		}
		m := d.cf.read[r.Slug]
		if m == nil {
			if d.cf.read == nil {
				d.cf.read = map[string]map[string]bool{}
			}
			m = map[string]bool{}
			d.cf.read[r.Slug] = m
		}
		if len(m) >= maxReads {
			if d.cf.readFull == nil {
				d.cf.readFull = map[string]bool{}
			}
			d.cf.readFull[r.Slug] = true
			continue
		}
		m[r.File] = true
	}
	d.mu.Unlock()
	for k := range gone {
		if err := d.DB.DropReads(k.slug, k.born); err != nil {
			log.Printf("restore reads: drop %s: %v", k.slug, err)
		}
	}
}

// refreshBaseAfterLand fetches the base a session just landed into, so the
// other sessions of the repository see it moved (base relations) before
// the next pekoe new or land fetches it. In the background; a fetch that
// fails changes nothing.
func (d *Daemon) refreshBaseAfterLand(s *state.Session) {
	if s == nil || s.RepoDir == "" {
		return
	}
	base := s.Base
	if base == "" {
		base = gitx.DefaultBase(s.RepoDir)
	}
	d.landFetches.Add(1) // tests wait for it; shutdown does not (a fetch is safe to cut off)
	go func() {
		defer d.landFetches.Done()
		if _, err := fetchBaseRef(context.Background(), s.RepoDir, base); err != nil {
			// no origin: land moved the local base itself, which the next
			// scan sees anyway
			if err != errNoOrigin {
				log.Printf("land %s: fetch origin %s: %v", s.Slug, base, err)
			}
			return
		}
		d.kickConflicts()
	}()
}

// alsoChangedLocked names the other open sessions of s's repository whose
// change set (as of the last scan) already contains file. Caller holds d.mu.
func (d *Daemon) alsoChangedLocked(s *state.Session, file string) []string {
	if file == "" {
		return nil
	}
	var out []string
	for slug, files := range d.cf.changed {
		o := d.sessions[slug]
		if slug == s.Slug || o == nil || o.RepoID != s.RepoID || !forecastable(o) {
			continue
		}
		if files[file] {
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out
}

// kickConflicts rescans in the background, at most every few seconds and
// never two scans at once (tickLoop calls it periodically, edits sooner).
func (d *Daemon) kickConflicts() {
	now := time.Now().UnixNano()
	if now-d.cf.lastKick.Load() < int64(3*time.Second) {
		return
	}
	if !d.cf.running.CompareAndSwap(false, true) {
		return
	}
	d.cf.lastKick.Store(now)
	go func() {
		defer d.cf.running.Store(false)
		d.scanConflicts("")
	}()
}

type conflictsP struct {
	RepoID string `json:"repo_id"`
	Reads  bool   `json:"reads"` // add the read and base relations (status read | base)
}

func (d *Daemon) hConflicts(p conflictsP) (any, error) {
	d.cf.mu.Lock()
	defer d.cf.mu.Unlock()
	ps := d.scanConflictsLocked(p.RepoID)
	if p.Reads {
		ps = append(ps, pairsOf(d.cf.rels, p.RepoID)...)
	}
	return ps, nil
}

// agentConflictsEvery: how often a caller without the token may have the
// forecast recomputed. Each scan runs git in every open worktree, so an
// agent polling conflicts.list must not keep pekoed busy; within this the
// last scan (the background one included) is returned.
const agentConflictsEvery = 10 * time.Second

// hAgentConflicts is conflicts.list without the human token: the same
// pairs every session's overlaps already show in session.list, rescanned
// at most every agentConflictsEvery.
func (d *Daemon) hAgentConflicts(p conflictsP) (any, error) {
	d.cf.mu.Lock()
	defer d.cf.mu.Unlock()
	var ps []ConflictPair
	if !d.cf.scanned.IsZero() && time.Since(d.cf.scanned) < agentConflictsEvery {
		ps = pairsOf(d.cf.pairs, p.RepoID)
	} else {
		ps = d.scanConflictsLocked(p.RepoID)
	}
	if p.Reads {
		ps = append(ps, pairsOf(d.cf.rels, p.RepoID)...)
	}
	return ps, nil
}

type conflictsLogP struct {
	RepoID string `json:"repo_id"`
	Days   int    `json:"days"` // 0: 14
}

// hConflictsLog is conflicts.log: the relations peer_log recorded and the
// lands land_log counted over the last days, summed up (counts and file
// paths only).
func (d *Daemon) hConflictsLog(p conflictsLogP) (any, error) {
	days := p.Days
	if days <= 0 {
		days = 14
	}
	if days > 3660 {
		days = 3660
	}
	since := time.Now().AddDate(0, 0, -days)
	return d.DB.PeerLog(since, p.RepoID)
}
