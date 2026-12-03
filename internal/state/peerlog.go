package state

// The record of the conflict forecast's relations (daemon/conflicts.go):
// one row the first time a relation shows up, so how often sessions read
// what another changes, and which files they meet on, can be counted
// later (`pekoe conflicts --log`). Lands are counted next to it: whether
// they went through, and if not, whether the rebase or the tests stopped
// them.

import (
	"sort"
	"time"
)

// Kinds of PeerRelation.
const (
	PeerWriteRead = "write_read" // reader read a file another open session changes
	PeerBaseRead  = "base_read"  // reader read a file the base changed since reader branched
	PeerBaseWrite = "base_write" // reader changes a file the base changed since reader branched
	PeerConflict  = "conflict"   // committed changes of reader and peer do not merge
)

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
