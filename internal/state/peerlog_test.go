package state

import (
	"path/filepath"
	"testing"
	"time"
)

// A state.db that stage 0 wrote with the first kind names (write_read,
// base_read, base_write) is renamed when it is opened: the rows count
// under the new names, and a relation that was there under both names
// stays one row, with the earlier time.
func TestPeerLogRenamesOldKinds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-time.Hour)
	for _, r := range [][4]string{ // kind, reader, peer, file
		{"write_read", "a", "b", "x.go"},
		{"write_read", "a", "c", "x.go"},
		{"base_read", "a", "main", "y.go"},
		{"base_write", "b", "main", "z.go"},
		{"conflict", "a", "b", "x.go"},
	} {
		if _, err := db.db.Exec(`INSERT INTO peer_log (at, repo_id, kind, reader, reader_born, peer, file) VALUES (?, 'r', ?, ?, 'born', ?, ?)`,
			ts(t0), r[0], r[1], r[2], r[3]); err != nil {
			t.Fatal(err)
		}
	}
	// the same relation as base_read a/main/y.go, recorded later under the new name
	if _, err := db.db.Exec(`INSERT INTO peer_log (at, repo_id, kind, reader, reader_born, peer, file) VALUES (?, 'r', 'read_base', 'a', 'born', 'main', 'y.go')`,
		ts(t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sum, err := db.PeerLog(t0.Add(-time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{PeerReadPeer: 2, PeerReadBase: 1, PeerWriteBase: 1, PeerConflict: 1}
	if len(sum.Kinds) != len(want) {
		t.Fatalf("kinds: %v, want %v", sum.Kinds, want)
	}
	for k, n := range want {
		if sum.Kinds[k] != n {
			t.Fatalf("kinds: %v, want %v", sum.Kinds, want)
		}
	}
	var at string
	if err := db.db.QueryRow(`SELECT at FROM peer_log WHERE kind = ? AND reader = 'a' AND file = 'y.go'`, PeerReadBase).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at != ts(t0) {
		t.Fatalf("kept row's time: %s, want the earlier %s", at, ts(t0))
	}
	// still one row per (reader, reader_born, kind, peer, file)
	again, err := db.LogPeer(PeerRelation{RepoID: "r", Kind: PeerReadPeer, Reader: "a", ReaderBorn: "born", Peer: "b", File: "x.go"})
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Fatal("a renamed relation was recorded again")
	}
}

// A chance is counted once however often it is logged, by kind and in its
// repository.
func TestPeerChances(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, c := range []PeerChance{
		{RepoID: "r", Kind: ChancePair, A: "a", ABorn: "1", B: "b", BBorn: "2"},
		{RepoID: "r", Kind: ChancePair, A: "a", ABorn: "1", B: "b", BBorn: "2"}, // again
		{RepoID: "r", Kind: ChancePair, A: "a", ABorn: "1", B: "b", BBorn: "3"}, // a new b of the same name
		{RepoID: "r", Kind: ChanceBaseMoved, A: "a", ABorn: "1", B: "main", BBorn: "sha1"},
		{RepoID: "r", Kind: ChanceBaseMoved, A: "a", ABorn: "1", B: "main", BBorn: "sha1"},
		{RepoID: "r", Kind: ChanceBaseMoved, A: "a", ABorn: "1", B: "main", BBorn: "sha2"},
		{RepoID: "other", Kind: ChanceBaseMoved, A: "c", ABorn: "1", B: "main", BBorn: "sha3"},
	} {
		if _, err := db.LogChance(c); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)
	sum, err := db.PeerLog(since, "")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Chances != (ChanceSummary{Pairs: 2, BaseMoves: 3}) {
		t.Fatalf("chances: %+v", sum.Chances)
	}
	if sum, _ = db.PeerLog(since, "r"); sum.Chances != (ChanceSummary{Pairs: 2, BaseMoves: 2}) {
		t.Fatalf("chances in r: %+v", sum.Chances)
	}
	if sum, _ = db.PeerLog(time.Now().Add(time.Minute), ""); sum.Chances != (ChanceSummary{}) {
		t.Fatalf("chances after since: %+v", sum.Chances)
	}
}

// Read sets are kept per session (slug and birth) and dropped by either.
func TestPeerReads(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.AddReads("a", "1", []string{"f.txt", "g.txt"})
	db.AddReads("a", "1", []string{"f.txt"}) // again: one row
	db.AddReads("a", "0", []string{"old.txt"})
	db.AddReads("b", "1", []string{"h.txt"})
	rows, err := db.Reads()
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	db.DropReads("a", "0")
	if rows, _ := db.Reads(); len(rows) != 3 {
		t.Fatalf("after dropping a born 0: %+v", rows)
	}
	db.DropReads("a", "")
	if rows, _ := db.Reads(); len(rows) != 1 || rows[0] != (ReadRow{"b", "1", "h.txt"}) {
		t.Fatalf("after dropping a: %+v", rows)
	}
}
