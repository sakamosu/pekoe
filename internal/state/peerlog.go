package state

// The record of the conflict forecast's relations (daemon/conflicts.go):
// one row the first time a relation shows up, so how often sessions read
// what another changes, and which files they meet on, can be counted
// later (`pekoe conflicts --log`). Lands are counted next to it: whether
// they went through, and if not, whether the rebase or the tests stopped
// them. So are the chances for a relation (peer_chances: sessions open at
// once, a base moving under one), and each open session's read set
// (peer_reads), which a restart would otherwise lose.

import (
	"database/sql"
	"sort"
	"time"
)

// Kinds of PeerRelation.
const (
	PeerReadPeer  = "read_peer"  // reader read a file another open session changes
	PeerReadBase  = "read_base"  // reader read a file the base changed since reader branched
	PeerWriteBase = "write_base" // reader changes a file the base changed since reader branched
	PeerConflict  = "conflict"   // committed changes of reader and peer do not merge
)

// oldPeerKinds are the names stage 0 (PR #361) first wrote: old -> new.
// Open renames the rows that still carry them.
var oldPeerKinds = [][2]string{
	{"write_read", PeerReadPeer},
	{"base_read", PeerReadBase},
	{"base_write", PeerWriteBase},
}

// renamePeerKinds renames the old kinds in peer_log. A row whose new name
// is there already for the same (reader, reader_born, peer, file) is the
// same relation recorded twice: the old row goes, and the kept one takes
// the earlier time.
func renamePeerKinds(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, k := range oldPeerKinds {
		if _, err := tx.Exec(`UPDATE peer_log SET at = (SELECT min(o.at) FROM peer_log o WHERE o.kind = ? AND o.reader = peer_log.reader AND o.reader_born = peer_log.reader_born AND o.peer = peer_log.peer AND o.file = peer_log.file)
			WHERE kind = ? AND EXISTS (SELECT 1 FROM peer_log o WHERE o.kind = ? AND o.reader = peer_log.reader AND o.reader_born = peer_log.reader_born AND o.peer = peer_log.peer AND o.file = peer_log.file AND o.at < peer_log.at)`, k[0], k[1], k[0]); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE OR IGNORE peer_log SET kind = ? WHERE kind = ?`, k[1], k[0]); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM peer_log WHERE kind = ?`, k[0]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PeerRelation is one row of peer_log.
type PeerRelation struct {
	At          time.Time `json:"at"`
	RepoID      string    `json:"repo_id"`
	Kind        string    `json:"kind"`
	Reader      string    `json:"reader"` // the session the relation is about
	ReaderBorn  string    `json:"reader_born"`
	Peer        string    `json:"peer"` // the other session's slug, or the base's name
	File        string    `json:"file"`
	DeliveredAt string    `json:"delivered_at,omitempty"` // told to the reader (not yet: stage 1)
}

// LogPeer records r unless the same (reader, reader_born, kind, peer,
// file) is there already; it reports whether it was new.
func (d *DB) LogPeer(r PeerRelation) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := r.At
	if at.IsZero() {
		at = time.Now()
	}
	res, err := d.db.Exec(`INSERT OR IGNORE INTO peer_log (at, repo_id, kind, reader, reader_born, peer, file) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ts(at), r.RepoID, r.Kind, r.Reader, r.ReaderBorn, r.Peer, r.File)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Kinds of PeerChance: the chances for a relation, so that no relation
// tells "it never happened" from "it could not happen".
const (
	ChancePair      = "pair"       // A and B, open sessions of one repository, were open at once (once per pair)
	ChanceBaseMoved = "base_moved" // the base B moved to the commit BBorn under the open session A (once per tip)
)

// PeerChance is one row of peer_chances. A pair is recorded with A < B.
type PeerChance struct {
	At     time.Time `json:"at"`
	RepoID string    `json:"repo_id"`
	Kind   string    `json:"kind"`
	A      string    `json:"a"`
	ABorn  string    `json:"a_born"`
	B      string    `json:"b"`      // the other session's slug, or the base's name
	BBorn  string    `json:"b_born"` // the other session's birth, or the base's tip
}

// LogChance records c unless the same (kind, a, a_born, b, b_born) is
// there already; it reports whether it was new.
func (d *DB) LogChance(c PeerChance) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := c.At
	if at.IsZero() {
		at = time.Now()
	}
	res, err := d.db.Exec(`INSERT OR IGNORE INTO peer_chances (at, repo_id, kind, a, a_born, b, b_born) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ts(at), c.RepoID, c.Kind, c.A, c.ABorn, c.B, c.BBorn)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReadRow is one file of a session's read set (peer_reads): what the
// conflict forecast keeps of a session's reads across a restart.
type ReadRow struct {
	Slug string
	Born string
	File string
}

// AddReads adds files to the read set of the session slug born at born.
func (d *DB) AddReads(slug, born string, files []string) error {
	if len(files) == 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, f := range files {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO peer_reads (slug, born, file) VALUES (?, ?, ?)`, slug, born, f); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Reads lists every read set's files.
func (d *DB) Reads() ([]ReadRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, err := d.db.Query(`SELECT slug, born, file FROM peer_reads`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReadRow
	for rows.Next() {
		var r ReadRow
		if err := rows.Scan(&r.Slug, &r.Born, &r.File); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DropReads forgets the read set of slug: of the session born at born, or
// of every session of that name for "".
func (d *DB) DropReads(slug, born string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.Exec(`DELETE FROM peer_reads WHERE slug = ? AND (? = '' OR born = ?)`, slug, born, born)
	return err
}

// Land outcomes of LandRecord.Reason.
const (
	LandRebase = "rebase" // the rebase onto the base stopped (conflict)
	LandTest   = "test"   // [hooks] test failed
	LandOther  = "other"  // anything else after the rebase started (push, gh)
)

// LandRecord is one `pekoe land` that got as far as the rebase.
type LandRecord struct {
	At     time.Time `json:"at"`
	RepoID string    `json:"repo_id"`
	Slug   string    `json:"slug"`
	Born   string    `json:"born"`
	OK     bool      `json:"ok"`
	Reason string    `json:"reason,omitempty"` // LandRebase | LandTest | LandOther when not OK
}

func (d *DB) LogLand(r LandRecord) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := r.At
	if at.IsZero() {
		at = time.Now()
	}
	ok := 0
	if r.OK {
		ok = 1
	}
	_, err := d.db.Exec(`INSERT INTO land_log (at, repo_id, slug, born, ok, reason) VALUES (?, ?, ?, ?, ?, ?)`,
		ts(at), r.RepoID, r.Slug, r.Born, ok, r.Reason)
	return err
}

// Count is a name and how many.
type Count struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

// PeerLogSummary is what `pekoe conflicts --log` shows.
type PeerLogSummary struct {
	Since time.Time      `json:"since"`
	Kinds map[string]int `json:"kinds"` // kind -> relations
	Files []Count        `json:"files"` // relations per file, most first (hub files)
	Days  []Count        `json:"days"`  // relations per local day (YYYY-MM-DD), oldest first
	Lands LandSummary    `json:"lands"`
	// Chances: how often a relation could have shown up at all
	Chances ChanceSummary `json:"chances"`
}

// ChanceSummary counts the chances (peer_chances) first seen in the
// period: pairs of sessions open at once, and moves of a base under an
// open session.
type ChanceSummary struct {
	Pairs     int `json:"pairs"`
	BaseMoves int `json:"base_moves"`
}

// LandSummary counts the lands of the period.
type LandSummary struct {
	OK     int `json:"ok"`
	Rebase int `json:"rebase"`
	Test   int `json:"test"`
	Other  int `json:"other"`
}

// maxLogFiles bounds PeerLogSummary.Files.
const maxLogFiles = 200

// PeerLog sums up the relations and lands recorded since since (in repoID,
// or all repositories for "").
func (d *DB) PeerLog(since time.Time, repoID string) (PeerLogSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	sum := PeerLogSummary{Since: since, Kinds: map[string]int{}, Files: []Count{}, Days: []Count{}}
	rows, err := d.db.Query(`SELECT at, kind, file FROM peer_log WHERE at >= ? AND (? = '' OR repo_id = ?)`, ts(since), repoID, repoID)
	if err != nil {
		return sum, err
	}
	files, days := map[string]int{}, map[string]int{}
	for rows.Next() {
		var at, kind, file string
		if err := rows.Scan(&at, &kind, &file); err != nil {
			rows.Close()
			return sum, err
		}
		sum.Kinds[kind]++
		files[file]++
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			days[t.Local().Format("2006-01-02")]++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sum, err
	}
	for f, n := range files {
		sum.Files = append(sum.Files, Count{f, n})
	}
	sort.Slice(sum.Files, func(i, j int) bool {
		if sum.Files[i].N != sum.Files[j].N {
			return sum.Files[i].N > sum.Files[j].N
		}
		return sum.Files[i].Name < sum.Files[j].Name
	})
	if len(sum.Files) > maxLogFiles {
		sum.Files = sum.Files[:maxLogFiles]
	}
	for day, n := range days {
		sum.Days = append(sum.Days, Count{day, n})
	}
	sort.Slice(sum.Days, func(i, j int) bool { return sum.Days[i].Name < sum.Days[j].Name })

	cr, err := d.db.Query(`SELECT kind, count(*) FROM peer_chances WHERE at >= ? AND (? = '' OR repo_id = ?) GROUP BY kind`, ts(since), repoID, repoID)
	if err != nil {
		return sum, err
	}
	for cr.Next() {
		var kind string
		var n int
		if err := cr.Scan(&kind, &n); err != nil {
			cr.Close()
			return sum, err
		}
		switch kind {
		case ChancePair:
			sum.Chances.Pairs = n
		case ChanceBaseMoved:
			sum.Chances.BaseMoves = n
		}
	}
	cr.Close()
	if err := cr.Err(); err != nil {
		return sum, err
	}

	lr, err := d.db.Query(`SELECT ok, reason FROM land_log WHERE at >= ? AND (? = '' OR repo_id = ?)`, ts(since), repoID, repoID)
	if err != nil {
		return sum, err
	}
	defer lr.Close()
	for lr.Next() {
		var ok int
		var reason string
		if err := lr.Scan(&ok, &reason); err != nil {
			return sum, err
		}
		switch {
		case ok == 1:
			sum.Lands.OK++
		case reason == LandRebase:
			sum.Lands.Rebase++
		case reason == LandTest:
			sum.Lands.Test++
		default:
			sum.Lands.Other++
		}
	}
	return sum, lr.Err()
}
