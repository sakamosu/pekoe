package main

// conflicts: the conflict forecast between sessions.

import (
	"fmt"
	"strconv"
	"strings"

	"pekoe/internal/daemon"
	"pekoe/internal/state"
	"pekoe/internal/theme"
)

// cmdConflicts prints the conflict forecast: pairs of open sessions of the
// same repository that touch the same files, and whether their committed
// contents would conflict (git merge-tree) or merge automatically. --reads
// adds, for reference, the files a session read that another session
// changes or its base changed since it branched; --log sums up what was
// recorded of those relations and of lands.
func cmdConflicts(args []string) error {
	f, _, err := parseCmd("conflicts", args)
	if err != nil {
		return err
	}
	cl := connect()
	defer cl.Close()
	id := ""
	if f["repo"] != "" {
		r, err := resolveRepoFlag(cl, f["repo"])
		if err != nil {
			return err
		}
		id = r.ID
	}
	if f["log"] != "" {
		days := 0
		if v := f["days"]; v != "" {
			if days, err = strconv.Atoi(v); err != nil || days < 1 {
				return fmt.Errorf("--days %q: a number of days, 1 or more", v)
			}
		}
		var sum state.PeerLogSummary
		if err := cl.Call("conflicts.log", map[string]any{"repo_id": id, "days": days}, &sum); err != nil {
			return err
		}
		if jsonOut {
			printJSON(sum)
			return nil
		}
		printPeerLog(sum)
		return nil
	} else if f["days"] != "" {
		return fmt.Errorf("--days goes with --log")
	}
	reads := f["reads"] != ""
	var all []daemon.ConflictPair
	if err := cl.Call("conflicts.list", map[string]any{"repo_id": id, "reads": reads}, &all); err != nil {
		return err
	}
	if jsonOut {
		printJSON(all)
		return nil
	}
	var ps, rels []daemon.ConflictPair
	for _, p := range all {
		if p.Status == "read" || p.Status == "base" {
			rels = append(rels, p)
		} else {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		fmt.Println("no overlapping sessions")
	}
	th := theme.Load(nil)
	repos := map[string]bool{}
	for _, p := range all {
		repos[p.RepoID] = true
	}
	printPairs(ps, repos, th)
	if reads {
		printReads(rels, repos, th)
	}
	return nil
}

func printPairs(ps []daemon.ConflictPair, repos map[string]bool, th *theme.Theme) {
	ic := theme.Icons(theme.IconsFromEnv())
	for _, p := range ps {
		role, word, files := theme.Warn, "overlap ", strings.Join(p.Files, ", ")+th.FG(theme.Dim, "  (auto-merges)")
		if p.Status == "conflict" {
			role, word, files = theme.Err, "conflict", strings.Join(p.ConflictFiles, ", ")
		}
		repo := ""
		if len(repos) > 1 {
			repo = th.FG(theme.Dim, p.RepoID) + "  "
		}
		fmt.Printf("%s %s  %s%s %s %s  %s\n", th.FG(role, ic.Warning), th.FG(role, word), repo, p.A, th.FG(theme.Dim, "↔"), p.B, files)
	}
}

// printReads lists the read and base relations: for reference, in dim
// words and with no warning icon (they order work; they block nothing).
func printReads(rels []daemon.ConflictPair, repos map[string]bool, th *theme.Theme) {
	if len(rels) == 0 {
		fmt.Println(th.FG(theme.Dim, "no reads changed elsewhere"))
		return
	}
	fmt.Println(th.FG(theme.Dim, "reads changed elsewhere (reference: they do not block a merge)"))
	for _, p := range rels {
		repo := ""
		if len(repos) > 1 {
			repo = th.FG(theme.Dim, p.RepoID) + "  "
		}
		if p.Status == "base" {
			var parts []string
			if len(p.Files) > 0 {
				parts = append(parts, strings.Join(p.Files, ", ")+th.FG(theme.Dim, " (read)"))
			}
			if len(p.Changed) > 0 {
				parts = append(parts, strings.Join(p.Changed, ", ")+th.FG(theme.Dim, " (changed here too)"))
			}
			fmt.Printf("  %s  %s%s %s %s  %s\n", th.FG(theme.Dim, "base"), repo, p.A, th.FG(theme.Dim, "←"), p.B+th.FG(theme.Dim, " moved"), strings.Join(parts, th.FG(theme.Dim, " · ")))
			continue
		}
		fmt.Printf("  %s  %s%s %s %s  %s\n", th.FG(theme.Dim, "read"), repo, p.A, th.FG(theme.Dim, "←"), p.B, strings.Join(p.Files, ", "))
	}
}

// printPeerLog prints conflicts.log: relations by kind, the chances for
// one (so that none reads as "none happened" or "none could happen"),
// lands, the files relations meet on most (hub files) and relations per
// day.
func printPeerLog(s state.PeerLogSummary) {
	th := theme.Load(nil)
	dim := func(x string) string { return th.FG(theme.Dim, x) }
	fmt.Printf("%s\n", dim("since "+s.Since.Local().Format("2006-01-02 15:04")))
	fmt.Printf("relations  %s %d · %s %d · %s %d · %s %d\n",
		dim(state.PeerReadPeer), s.Kinds[state.PeerReadPeer], dim(state.PeerReadBase), s.Kinds[state.PeerReadBase],
		dim(state.PeerWriteBase), s.Kinds[state.PeerWriteBase], dim(state.PeerConflict), s.Kinds[state.PeerConflict])
	c := s.Chances
	fmt.Printf("chances    %s %d · %s %d\n", dim("sessions open at once"), c.Pairs, dim("base moved under one"), c.BaseMoves)
	if s.Kinds[state.PeerReadPeer]+s.Kinds[state.PeerReadBase]+s.Kinds[state.PeerWriteBase]+s.Kinds[state.PeerConflict] == 0 {
		// what no relation means: none in the chances there were, or no chance for one
		if c.Pairs+c.BaseMoves == 0 {
			fmt.Println(dim("           no relation: no chance for one (no sessions open at once, no base moved)"))
		} else {
			fmt.Println(dim("           no relation in those chances"))
		}
	}
	l := s.Lands
	fmt.Printf("lands      %s %d · %s %d · %s %d · %s %d\n", dim("ok"), l.OK, dim("rebase conflict"), l.Rebase, dim("tests failed"), l.Test, dim("other"), l.Other)
	if len(s.Files) > 0 {
		fmt.Println("files")
		for i, c := range s.Files {
			if i == 20 {
				fmt.Println(dim(fmt.Sprintf("  … %d more (--json for all)", len(s.Files)-20)))
				break
			}
			fmt.Printf("  %4d  %s\n", c.N, c.Name)
		}
	}
	if len(s.Days) > 0 {
		fmt.Println("days")
		for _, c := range s.Days {
			fmt.Printf("  %s  %d\n", c.Name, c.N)
		}
	}
}
