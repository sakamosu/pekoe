package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// pathWorld is a PATH holding pekoe-voice-say and pekoe-voice-voicevox
// that leave a mark when run, and a fake pekoe (the bundled say).
type pathWorld struct {
	pathDir, say, voicevox, self, data string
	logs                               []string
	mu                                 sync.Mutex
}

func newPathWorld(t *testing.T) *pathWorld {
	t.Helper()
	dir := t.TempDir()
	w := &pathWorld{pathDir: filepath.Join(dir, "path"), data: filepath.Join(dir, "data")}
	w.say = fakeBackend(t, w.pathDir, CandidatePrefix+"say")
	w.voicevox = fakeBackend(t, w.pathDir, CandidatePrefix+"voicevox")
	w.self = fakeBackend(t, filepath.Join(dir, "pekoe-bin"), "fake-pekoe")
	t.Setenv("PATH", w.pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return w
}

func (w *pathWorld) opts(backend, fallback string, backends map[string]string) Options {
	return Options{Backend: backend, Fallback: fallback, Backends: backends, Self: w.self, Dir: w.data, Timeouts: fast,
		Logf: func(f string, a ...any) {
			w.mu.Lock()
			w.logs = append(w.logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
			w.mu.Unlock()
		}}
}

func (w *pathWorld) noPathRun(t *testing.T) {
	t.Helper()
	for _, p := range []string{w.say, w.voicevox} {
		if m := marked(p); m != "" {
			t.Errorf("%s in PATH was run: %q", filepath.Base(p), m)
		}
	}
}

// (1) backend = "say" runs the bundled one (pekoe voice-backend-say), never
// the pekoe-voice-say in PATH.
func TestPathSayIsBundled(t *testing.T) {
	w := newPathWorld(t)
	e := New(w.opts("say", "", nil))
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Synth(context.Background(), "テスト", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	if got := marked(w.self); !strings.Contains(got, BuiltinCommand+" version") || !strings.Contains(got, BuiltinCommand+" synth") {
		t.Fatalf("the bundled say was not run: %q", got)
	}
	if st := e.Status(); st.Using != "say" || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	w.noPathRun(t)
	// a [voice.backends] say = … is not used either
	e = New(w.opts("say", "", map[string]string{"say": w.say}))
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.noPathRun(t)
}

// (2) backend = "voicevox" missing from [voice.backends]: PATH's
// pekoe-voice-voicevox is not run, the fallback is used, and why is kept.
func TestPathNameNotConfigured(t *testing.T) {
	w := newPathWorld(t)
	e := New(w.opts("voicevox", "say", nil))
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := e.Status()
	if st.Using != "say" || !strings.Contains(st.Error, `"voicevox" is not in [voice.backends]`) {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(strings.Join(w.logs, "\n"), "voicevox cannot be used") {
		t.Errorf("not logged: %q", w.logs)
	}
	if _, err := e.Synth(context.Background(), "x", "tapi", "en"); err != nil {
		t.Fatal(err)
	}
	w.noPathRun(t)
	if !strings.Contains(marked(w.self), BuiltinCommand+" synth") {
		t.Fatal("the fallback did not synthesize")
	}
}

// (3) a relative path, ~user/, a missing file, a file that cannot be
// executed: all fall back the same way, PATH untouched.
func TestPathBadPathsFallBack(t *testing.T) {
	w := newPathWorld(t)
	plain := filepath.Join(t.TempDir(), "pekoe-voice-voicevox")
	os.WriteFile(plain, []byte("#!/bin/sh\ntouch "+plain+".called\n"), 0o644)
	dir := t.TempDir()
	for name, c := range map[string]struct{ path, reason string }{
		"relative":     {"pekoe-voice-voicevox", "not an absolute path"},
		"relative dot": {"./pekoe-voice-voicevox", "not an absolute path"},
		"tilde user":   {"~root/pekoe-voice-voicevox", "only ~/ is expanded"},
		"missing":      {filepath.Join(dir, "nope"), "no such file"},
		"not exec":     {plain, "not executable"},
		"directory":    {dir, "not a regular file"},
		"empty":        {"", "the path is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			w.logs = nil
			e := New(w.opts("voicevox", "say", map[string]string{"voicevox": c.path}))
			if err := e.Select(context.Background()); err != nil {
				t.Fatal(err)
			}
			if st := e.Status(); st.Using != "say" || !strings.Contains(st.Error, c.reason) {
				t.Fatalf("%+v, want using say and %q", st, c.reason)
			}
			w.noPathRun(t)
			if marked(plain) != "" {
				t.Fatal("the non-executable file ran")
			}
		})
	}
}

// (4) ~/ is expanded and the backend runs.
func TestPathTildeExpanded(t *testing.T) {
	w := newPathWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	vv := fakeBackend(t, filepath.Join(home, "bin"), "fake-ok")
	e := New(w.opts("voicevox", "say", map[string]string{"voicevox": "~/bin/fake-ok"}))
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.Status(); st.Using != "voicevox" || st.Error != "" {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(marked(vv), "version") {
		t.Fatal("not run")
	}
	w.noPathRun(t)
}

// (5) listing the candidates in PATH never starts them, and List runs only
// the bundled say and [voice.backends].
func TestPathCandidatesNotRun(t *testing.T) {
	w := newPathWorld(t)
	c := Candidates(os.Getenv("PATH"))
	got := map[string]Candidate{}
	for _, x := range c {
		got[x.Name] = x
	}
	if got["voicevox"].Path != w.voicevox || got["voicevox"].Line != `voicevox = "`+w.voicevox+`"` || got["say"].Path != w.say {
		t.Fatalf("candidates %+v", c)
	}
	w.noPathRun(t)

	e := New(w.opts("say", "", nil))
	infos, cands := e.List(context.Background(), os.Getenv("PATH"))
	if len(infos) != 1 || infos[0].Name != "say" || infos[0].Check != "ok" || len(infos[0].Voices) == 0 {
		t.Fatalf("infos %+v", infos)
	}
	if len(cands) != len(c) {
		t.Fatalf("cands %+v", cands)
	}
	w.noPathRun(t)
}

// Candidates: the first of a name in PATH order wins; non-executables,
// relative directories and bad names are left out.
func TestCandidatesFilter(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(a, "pekoe-voice-x"), []byte{}, 0o755)
	os.WriteFile(filepath.Join(b, "pekoe-voice-x"), []byte{}, 0o755)
	os.WriteFile(filepath.Join(b, "pekoe-voice-plain"), []byte{}, 0o644)
	os.WriteFile(filepath.Join(b, "pekoe-voice-Bad_Name"), []byte{}, 0o755)
	os.Mkdir(filepath.Join(b, "pekoe-voice-dir"), 0o755)
	c := Candidates(strings.Join([]string{"relative", a, b}, string(os.PathListSeparator)))
	if len(c) != 1 || c[0].Path != filepath.Join(a, "pekoe-voice-x") {
		t.Fatalf("%+v", c)
	}
}

func TestListWarnings(t *testing.T) {
	w := newPathWorld(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	inHome := fakeBackend(t, filepath.Join(home, "bin"), "fake-ok")
	broken := fakeBackend(t, t.TempDir(), "fake-fail")
	e := New(w.opts("mine", "say", map[string]string{"mine": inHome, "broken": broken, "say": w.say, "Bad": "/x"}))
	infos, _ := e.List(context.Background(), "")
	by := map[string]Info{}
	for _, in := range infos {
		by[in.Name] = in
	}
	if len(infos) != 4 || infos[0].Name != "say" {
		t.Fatalf("%+v", infos)
	}
	if in := by["mine"]; in.Check != "ok" || len(in.Warnings) != 1 || !strings.Contains(in.Warnings[0], "under the home directory") {
		t.Errorf("mine %+v", in)
	}
	if in := by["broken"]; !strings.Contains(in.Check, "boom") {
		t.Errorf("broken %+v", in)
	}
	if in := by["Bad"]; len(in.Warnings) == 0 || !strings.Contains(in.Check, "not a backend name") {
		t.Errorf("Bad %+v", in)
	}
	if !by["say"].Fallback {
		t.Errorf("say is the fallback: %+v", by["say"])
	}
	w.noPathRun(t)
}

func TestHomeWarning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if HomeWarning("/opt/homebrew/bin/pekoe-voice-x") != "" {
		t.Error("warned outside home")
	}
	if HomeWarning(filepath.Join(home, ".local", "bin", "x")) == "" {
		t.Error("no warning under home")
	}
	// a link outside home pointing into it
	target := filepath.Join(home, "real")
	os.WriteFile(target, nil, 0o755)
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(target, link)
	if HomeWarning(link) == "" {
		t.Error("no warning for a link into home")
	}
}

// Neither the backend nor the fallback usable: nothing is used and the
// reason names both; Synth says so without running anything else.
func TestBothUnusable(t *testing.T) {
	w := newPathWorld(t)
	o := w.opts("voicevox", "other", map[string]string{"voicevox": fakeBackend(t, t.TempDir(), "fake-v2")})
	e := New(o)
	if err := e.Select(context.Background()); err == nil {
		t.Fatal("no error")
	}
	st := e.Status()
	if st.Using != "" || !strings.Contains(st.Error, `speaks protocol "2"`) || !strings.Contains(st.Error, `fallback: voice backend other path: "other" is not in [voice.backends]`) {
		t.Fatalf("%+v", st)
	}
	_, err := e.Synth(context.Background(), "x", "tapi", "ja")
	if err == nil {
		t.Fatal("synth without a backend")
	}
	// the fallback was just checked and failed: nothing to try again
	if _, _, s := e.FallbackFor(err); s != nil {
		t.Fatal("offered the fallback with neither usable")
	}
	// no fallback configured
	e = New(w.opts("voicevox", "", nil))
	if err := e.Select(context.Background()); err == nil || e.Status().Using != "" {
		t.Fatalf("%v %+v", err, e.Status())
	}
	w.noPathRun(t)
}

// Failover (called by the speech queue after repeated failures) switches
// to the fallback once; RecheckSoon after it the configured backend is asked
// again and used when it passes; when its check fails, RecheckAfter later.
func TestFailoverAndRecheck(t *testing.T) {
	w := newPathWorld(t)
	flaky := fakeBackend(t, t.TempDir(), "fake-flaky")
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	o := w.opts("vv", "say", map[string]string{"vv": flaky})
	o.Now = func() time.Time { return now }
	e := New(o)
	ctx := context.Background()
	if err := e.Select(ctx); err != nil || e.Status().Using != "vv" {
		t.Fatalf("%v %+v", err, e.Status())
	}
	os.WriteFile(flaky+".broken", nil, 0o600)
	if _, err := e.Synth(ctx, "x", "tapi", "ja"); err == nil || !strings.Contains(err.Error(), "flaky: broken") {
		t.Fatalf("want the backend's reason, got %v", err)
	}
	if !e.Failover() {
		t.Fatal("did not switch")
	}
	if st := e.Status(); st.Using != "say" || st.Error == "" {
		t.Fatalf("%+v", st)
	}
	if e.Failover() {
		t.Fatal("switched twice (already on the fallback: the queue pauses)")
	}
	if _, err := e.Synth(ctx, "y", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	checks := func() int { return strings.Count(marked(flaky), "check\n") }
	before := checks()
	now = now.Add(RecheckSoon - time.Second)
	e.Synth(ctx, "y2", "tapi", "ja")
	e.wait()
	if checks() != before {
		t.Fatal("asked again before RecheckSoon")
	}
	// still broken then: stays on the fallback, the next is RecheckAfter away
	now = now.Add(time.Second)
	e.Synth(ctx, "z", "tapi", "ja")
	e.wait()
	if e.Status().Using != "say" || checks() != before+1 {
		t.Fatalf("went back to a broken backend, or did not ask it (%d checks)", checks()-before)
	}
	// mended: 4 minutes is not yet, 5 more is
	os.Remove(flaky + ".broken")
	now = now.Add(4 * time.Minute)
	e.Synth(ctx, "a", "tapi", "ja")
	e.wait()
	if e.Status().Using != "say" {
		t.Fatal("asked again too soon")
	}
	now = now.Add(time.Minute)
	if _, err := e.Synth(ctx, "b", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	e.wait() // the recheck runs on its own; "b" was the fallback's
	if st := e.Status(); st.Using != "vv" || st.Error != "" {
		t.Fatalf("did not go back: %+v", st)
	}
	w.noPathRun(t)
}

// onFallbackSlow is an engine on the fallback (say) whose configured
// backend passes again but takes slow to check, RecheckAfter after the
// switch.
func onFallbackSlow(t *testing.T, slow time.Duration) (*Engine, *pathWorld) {
	t.Helper()
	w := newPathWorld(t)
	vv := fakeBackend(t, t.TempDir(), "fake-slowcheck")
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	o := w.opts("vv", "say", map[string]string{"vv": vv})
	o.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	e := New(o)
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !e.Failover() || e.Status().Using != "say" {
		t.Fatalf("did not switch: %+v", e.Status())
	}
	os.WriteFile(vv+".slow", []byte(slow.String()), 0o600)
	mu.Lock()
	now = now.Add(RecheckAfter)
	mu.Unlock()
	return e, w
}

// bughunt4 M1 (a): the recheck has its own time (Version+Check), not the
// sentence's synth time: a backend that takes longer to check than one
// synth may take still goes back.
func TestRecheckOutsideSynthTime(t *testing.T) {
	e, w := onFallbackSlow(t, 3*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	e.Synth(ctx, "x", "tapi", "ja")
	e.wait()
	if st := e.Status(); st.Using != "vv" || st.Error != "" {
		t.Fatalf("did not go back: %+v (log %q)", st, w.logs)
	}
}

// bughunt4 M1 (b): the sentence that starts the recheck is synthesized
// with the fallback in its own time, not dropped for the recheck's.
func TestRecheckKeepsTheSentence(t *testing.T) {
	e, _ := onFallbackSlow(t, 3*time.Second)
	defer e.wait()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p, err := e.Synth(ctx, "x", "tapi", "ja")
	if err != nil {
		t.Fatalf("the sentence was lost to the recheck: %v", err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
		t.Fatalf("no wav at %s: %v", p, err)
	}
	// one recheck at a time: the next sentence does not start another
	if _, err := e.Synth(context.Background(), "y", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
}

// Synth with nothing in use selects on the select's own time: a sentence
// whose time runs out first does not make the backend look unusable.
func TestSynthSelectOutsideSynthTime(t *testing.T) {
	w := newPathWorld(t)
	vv := fakeBackend(t, t.TempDir(), "fake-slowcheck")
	os.WriteFile(vv+".slow", []byte("1s"), 0o600)
	e := New(w.opts("vv", "say", map[string]string{"vv": vv}))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := e.Synth(ctx, "x", "tapi", "ja"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the sentence's timeout, got %v", err)
	}
	e.wait()
	if st := e.Status(); st.Using != "vv" || st.Error != "" {
		t.Fatalf("%+v", st)
	}
}

// FallbackFor (10.5): a failure of the configured backend is offered to
// the fallback for the same sentence; a failure of the fallback itself, or
// with no fallback, is not. After Failover the configured backend is not
// run for synth.
func TestFallbackFor(t *testing.T) {
	w := newPathWorld(t)
	flaky := fakeBackend(t, t.TempDir(), "fake-flaky")
	e := New(w.opts("vv", "say", map[string]string{"vv": flaky}))
	ctx := context.Background()
	if err := e.Select(ctx); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(flaky+".broken", nil, 0o600)
	_, err := e.Synth(ctx, "x", "tapi", "ja")
	if err == nil {
		t.Fatal("no error")
	}
	failed, name, synth := e.FallbackFor(err)
	if failed != "vv" || name != "say" || synth == nil {
		t.Fatalf("FallbackFor = %q %q %v", failed, name, synth != nil)
	}
	before := marked(w.self)
	p, err := synth(ctx, "x", "tapi", "ja")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
		t.Fatalf("no wav at %s: %v", p, err)
	}
	if got := strings.TrimPrefix(marked(w.self), before); !strings.Contains(got, BuiltinCommand+" check") || !strings.Contains(got, BuiltinCommand+" synth --voice tapi --lang ja") {
		t.Fatalf("the fallback was not checked and run: %q", got)
	}
	// kept: a second retry does not check it again
	before = marked(w.self)
	if _, err := synth(ctx, "y", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimPrefix(marked(w.self), before); strings.Contains(got, "check") || !strings.Contains(got, "synth") {
		t.Fatalf("second retry ran %q", got)
	}
	if st := e.Status(); st.Using != "vv" {
		t.Fatalf("a retry switched the backend: %+v", st)
	}
	// not offered: an error that is no backend's, the fallback's own
	if _, _, s := e.FallbackFor(errors.New("other")); s != nil {
		t.Error("offered for a plain error")
	}
	if _, _, s := e.FallbackFor(&Error{Backend: "say", Op: "synth", Reason: "x"}); s != nil {
		t.Error("offered for the fallback's own failure")
	}
	// switched: synth runs only the fallback
	if !e.Failover() {
		t.Fatal("did not switch")
	}
	before = marked(flaky)
	if _, err := e.Synth(ctx, "z", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimPrefix(marked(flaky), before); got != "" {
		t.Fatalf("the configured backend ran after the switch: %q", got)
	}
	// no fallback configured: nothing to offer
	e = New(w.opts("vv", "", map[string]string{"vv": flaky}))
	if _, _, s := e.FallbackFor(&Error{Backend: "vv", Op: "synth", Reason: "x"}); s != nil {
		t.Error("offered with no fallback")
	}
	w.noPathRun(t)
}

func TestFailoverWithoutFallback(t *testing.T) {
	w := newPathWorld(t)
	e := New(w.opts("say", "", nil))
	e.Select(context.Background())
	if e.Failover() {
		t.Fatal("switched to nothing")
	}
	// a fallback that cannot be used
	e = New(w.opts("say", "gone", nil))
	e.Select(context.Background())
	if e.Failover() || e.Status().Using != "say" {
		t.Fatalf("%+v", e.Status())
	}
}

// tapi sentences are cached (the second Synth runs nothing); reader
// sentences are not, and Release removes them.
func TestSynthCache(t *testing.T) {
	w := newPathWorld(t)
	e := New(w.opts("say", "", nil))
	ctx := context.Background()
	p1, err := e.Synth(ctx, "csv export、確認待ちだよ", "tapi", "ja")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p1) != filepath.Join(w.data, "voice", "cache") {
		t.Fatalf("not in the cache: %s", p1)
	}
	calls := strings.Count(marked(w.self), "synth")
	p2, err := e.Synth(ctx, "csv export、確認待ちだよ", "tapi", "ja")
	if err != nil || p2 != p1 || strings.Count(marked(w.self), "synth") != calls {
		t.Fatalf("cache missed: %s %v", p2, err)
	}
	if p3, _ := e.Synth(ctx, "csv export、確認待ちだよ", "tapi", "en"); p3 == p1 {
		t.Fatal("the language is not in the key")
	}
	r, err := e.Synth(ctx, "an agent's words", ReaderVoice, "en")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r, filepath.Join(w.data, "voice", "tmp")+string(filepath.Separator)) {
		t.Fatalf("reader sentence at %s", r)
	}
	ents, _ := os.ReadDir(filepath.Join(w.data, "voice", "cache"))
	if len(ents) != 2 {
		t.Fatalf("cache holds %d files (the reader sentence must not be kept)", len(ents))
	}
	e.Release(p1) // a cached file is left alone
	if _, err := os.Stat(p1); err != nil {
		t.Fatal("Release removed a cached file")
	}
	e.Release(r)
	if _, err := os.Stat(filepath.Dir(r)); !os.IsNotExist(err) {
		t.Fatal("Release left the reader file")
	}
	// nothing is left in voice/tmp
	if ents, _ := os.ReadDir(filepath.Join(w.data, "voice", "tmp")); len(ents) != 0 {
		t.Fatalf("voice/tmp: %v", ents)
	}
}

// The bundled say's voices ([voice.say], Options.Variant) are part of the
// cache key: another voice is synthesized again, not served from the cache.
func TestSynthCacheVariant(t *testing.T) {
	w := newPathWorld(t)
	ctx := context.Background()
	o := w.opts("say", "", nil)
	o.Variant = "ja=Kyoko"
	p1, err := New(o).Synth(ctx, "ci、終わったよ", "tapi", "ja")
	if err != nil {
		t.Fatal(err)
	}
	o.Variant = "ja=Otoya"
	p2, err := New(o).Synth(ctx, "ci、終わったよ", "tapi", "ja")
	if err != nil {
		t.Fatal(err)
	}
	if p1 == p2 {
		t.Fatal("another [voice.say] voice was served from the cache")
	}
}

// MaxSynth synth calls of the bundled say run at once through the engine.
func TestEngineSayInParallel(t *testing.T) {
	w := newPathWorld(t)
	w.self = fakeBackend(t, t.TempDir(), "fake-pekoe-pair")
	e := New(w.opts("say", "", nil))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.Synth(context.Background(), "x"+string(rune('a'+i)), ReaderVoice, "ja")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if cap(e.sem) != 2 {
		t.Fatalf("limit %d", cap(e.sem))
	}
}

// slowWorld is an engine on an external backend whose synth takes d, with
// limit for its synth.
func slowWorld(t *testing.T, d, limit time.Duration) (e *Engine, w *pathWorld, fake string) {
	t.Helper()
	w = newPathWorld(t)
	fake = fakeBackend(t, t.TempDir(), "fake-slowsynth")
	os.WriteFile(fake+".slow", []byte(d.String()), 0o600)
	o := w.opts("vv", "say", map[string]string{"vv": fake})
	o.SynthTimeout = limit
	e = New(o)
	if err := e.Select(context.Background()); err != nil || e.Status().Using != "vv" {
		t.Fatalf("%v %+v", err, e.Status())
	}
	return e, w, fake
}

func (w *pathWorld) noTmp(t *testing.T) {
	t.Helper()
	if ents, _ := os.ReadDir(filepath.Join(w.data, "voice", "tmp")); len(ents) != 0 {
		t.Errorf("left in voice/tmp: %v", ents)
	}
}

// An external backend has SynthTimeout, not the bundled say's time: a slow
// synth within it works, one past it is stopped and offered the fallback.
func TestExternalSynthTimeout(t *testing.T) {
	e, w, fake := slowWorld(t, 800*time.Millisecond, 4*time.Second)
	p, err := e.Synth(context.Background(), "x", ReaderVoice, "ja")
	if err != nil {
		t.Fatalf("a synth within synth_timeout failed: %v", err)
	}
	e.Release(p)
	os.WriteFile(fake+".slow", []byte("60s"), 0o600)
	e.o.SynthTimeout = MinSynthTime
	e.using.Timeouts.Synth = e.o.SynthTimeout
	_, err = e.Synth(context.Background(), "x", ReaderVoice, "ja")
	var be *Error
	if !errors.As(err, &be) || !be.Timeout || !strings.Contains(err.Error(), "timed out after 1s") {
		t.Fatalf("want vv's time-out, got %v", err)
	}
	if _, name, s := e.FallbackFor(err); name != "say" || s == nil {
		t.Fatal("no fallback offered")
	}
	if _, err := os.Stat(fake + ".busy"); err == nil {
		t.Error("the stopped backend still runs")
	}
	w.noTmp(t)
}

// Resolve: synth_timeout (10s unset) for an external backend, the
// protocol's 3 seconds for the bundled say whatever it is.
func TestResolveSynthTimeout(t *testing.T) {
	w := newPathWorld(t)
	o := w.opts("vv", "say", map[string]string{"vv": fakeBackend(t, t.TempDir(), "fake-ok")})
	o.Timeouts = Timeouts{}
	for _, c := range []struct{ set, ext time.Duration }{{0, 10 * time.Second}, {7 * time.Second, 7 * time.Second}} {
		o.SynthTimeout = c.set
		for name, want := range map[string]time.Duration{"vv": c.ext, "say": 3 * time.Second} {
			b, err := Resolve(name, o)
			if err != nil || b.Timeouts.Synth != want {
				t.Errorf("%s with %s: %v %v", name, c.set, b, err)
			}
		}
	}
}

// One synth of an external backend runs at a time, and the wait for it is
// not taken off the next one's time.
func TestExternalSynthOneAtATime(t *testing.T) {
	e, _, fake := slowWorld(t, 600*time.Millisecond, 2*time.Second)
	var wg sync.WaitGroup
	errs := make([]error, 4) // 2.4s in all, past one's 2s
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.Synth(context.Background(), "x"+string(rune('a'+i)), ReaderVoice, "ja")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(fake + ".overlap"); err == nil {
		t.Error("two synths ran at once")
	}
}

// Giving a call up leaves nothing behind: one waiting for the slot returns
// at once without running; one running is stopped, and the next starts only
// after it ended. The bundled say does not wait for either.
func TestExternalSynthGivenUp(t *testing.T) {
	e, _, fake := slowWorld(t, 60*time.Second, 30*time.Second)
	synths := func() int { return strings.Count("\n"+marked(fake), "\nsynth ") }
	run := func() (context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := e.Synth(ctx, "x", ReaderVoice, "ja")
			done <- err
		}()
		return cancel, done
	}
	returns := func(what string, done chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal(what + " did not return")
			return nil
		}
	}
	cancel1, done1 := run()
	defer cancel1()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(fake + ".busy"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first synth did not start")
		}
	}
	cancel2, done2 := run()
	time.Sleep(50 * time.Millisecond)
	cancel2()
	err := returns("the waiting call", done2)
	var be *Error
	if !errors.As(err, &be) || be.Backend != "vv" {
		t.Errorf("the waiting call: %v", err)
	}
	if n := synths(); n != 1 {
		t.Errorf("%d synths run, want the first only", n)
	}
	if _, _, s := e.FallbackFor(err); s == nil {
		t.Error("no fallback")
	} else if p, err := s(context.Background(), "x", ReaderVoice, "ja"); err != nil {
		t.Errorf("the fallback waited for the external slot: %v", err)
	} else {
		e.Release(p)
	}
	os.WriteFile(fake+".slow", []byte("10ms"), 0o600) // for the next one
	_, done3 := run()
	cancel1()
	if err := returns("the running call", done1); err == nil {
		t.Error("the given-up call succeeded")
	}
	if err := returns("the next call", done3); err != nil {
		t.Errorf("the next call: %v", err)
	}
	if _, err := os.Stat(fake + ".overlap"); err == nil {
		t.Error("the next call started before the given-up one ended")
	}
	if n := synths(); n != 2 {
		t.Errorf("%d synths, want 2", n)
	}
}

// PEKOE_VOICE_SYNTH_TIMEOUT_MS through the engine: an external backend is
// told synth_timeout.
func TestExternalSynthTimeoutEnv(t *testing.T) {
	w := newPathWorld(t)
	fake := fakeBackend(t, t.TempDir(), "fake-env")
	o := w.opts("vv", "", map[string]string{"vv": fake})
	o.SynthTimeout = 7500 * time.Millisecond
	if _, err := New(o).Synth(context.Background(), "x", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(fake + ".env")
	if !strings.Contains(string(raw), `"`+SynthTimeoutEnv+`":"7500"`) {
		t.Fatalf("%s", raw)
	}
}

func TestCleanTmp(t *testing.T) {
	w := newPathWorld(t)
	now := time.Now()
	o := w.opts("say", "", nil)
	o.Now = func() time.Time { return now }
	e := New(o)
	base := filepath.Join(w.data, "voice", "tmp")
	os.MkdirAll(filepath.Join(base, "old"), 0o700)
	os.MkdirAll(filepath.Join(base, "new"), 0o700)
	os.Chtimes(filepath.Join(base, "old"), now.Add(-time.Hour), now.Add(-time.Hour))
	e.CleanTmp(10 * time.Minute)
	if _, err := os.Stat(filepath.Join(base, "old")); !os.IsNotExist(err) {
		t.Error("old left")
	}
	if _, err := os.Stat(filepath.Join(base, "new")); err != nil {
		t.Error("new removed")
	}
}

// The speech queue (internal/voice) takes a synthesizer of this shape and a
// failover function; the daemon hands it an Engine. Kept here so a change on
// either side shows up at compile time without importing internal/voice.
var _ interface {
	Synth(ctx context.Context, text, voice, lang string) (wavPath string, err error)
	Failover() bool
} = (*Engine)(nil)

// An external backend's cache-key is part of the cache key: changing its
// settings synthesizes the same sentence again, the same settings are
// served from the cache. exit 2 keeps the key of before; a failure, a
// timeout or bad output skips the cache (and logs why).
func TestSynthCacheKeyOfBackend(t *testing.T) {
	w := newPathWorld(t)
	fake := fakeBackend(t, t.TempDir(), "fake-ckey")
	o := w.opts("vv", "", map[string]string{"vv": fake})
	o.Timeouts.CacheKey = 300 * time.Millisecond
	e := New(o)
	ctx := context.Background()
	const text = "みんな手が空いたよ"
	setKey := func(s string) {
		t.Helper()
		if err := os.WriteFile(fake+".ckey", []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	synths := func() int { return strings.Count("\n"+marked(fake), "\nsynth ") }
	say := func() string {
		t.Helper()
		p, err := e.Synth(ctx, text, "tapi", "ja")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	cacheDir := filepath.Join(w.data, "voice", "cache")

	setKey("voicevox-zundamon\n")
	p1 := say()
	if filepath.Dir(p1) != cacheDir || synths() != 1 {
		t.Fatalf("not cached: %s, %d synths", p1, synths())
	}
	if p := say(); p != p1 || synths() != 1 {
		t.Fatalf("the same cache-key was not served from the cache: %s, %d synths", p, synths())
	}
	setKey("aivis-mao\n") // the settings changed: same backend name, path and version
	p2 := say()
	if p2 == p1 || filepath.Dir(p2) != cacheDir || synths() != 2 {
		t.Fatalf("a new cache-key was served the old WAV: %s, %d synths", p2, synths())
	}
	setKey("voicevox-zundamon\n")
	if p := say(); p != p1 || synths() != 2 {
		t.Fatalf("back to the first settings: %s, %d synths", p, synths())
	}

	// exit 2: the key of a backend without cache-key, as before
	setKey("exit2")
	p3 := say()
	if want := filepath.Join(cacheDir, Key("vv", "1", "tapi", "ja", text)+".wav"); p3 != want {
		t.Fatalf("exit 2 changed the key: %s, want %s", p3, want)
	}
	if p := say(); p != p3 || synths() != 3 {
		t.Fatalf("exit 2 not served from the cache: %d synths", synths())
	}

	// failures: synthesized every time, not into the cache, the reason logged
	before, _ := os.ReadDir(cacheDir)
	for i, bad := range []string{"exit1", "hang", "two\nlines\n", ""} {
		setKey(bad)
		p := say()
		if !strings.HasPrefix(p, filepath.Join(w.data, "voice", "tmp")+string(filepath.Separator)) {
			t.Fatalf("%q: served %s (the cache must not be used)", bad, p)
		}
		if synths() != 4+i {
			t.Fatalf("%q: %d synths", bad, synths())
		}
		e.Release(p)
	}
	after, _ := os.ReadDir(cacheDir)
	if len(after) != len(before) {
		t.Fatalf("a sentence was put in the cache while cache-key failed: %d → %d files", len(before), len(after))
	}
	w.mu.Lock()
	n := 0
	for _, l := range w.logs {
		if strings.Contains(l, "not using the cache") && strings.Contains(l, "cache-key") {
			n++
		}
	}
	w.mu.Unlock()
	if n != 4 {
		t.Fatalf("%d log lines for 4 failures: %q", n, w.logs)
	}
	if ents, _ := os.ReadDir(filepath.Join(w.data, "voice", "tmp")); len(ents) != 0 {
		t.Fatalf("voice/tmp: %v", ents)
	}
}

// The bundled say is not asked cache-key: [voice.say] (Variant) is its key.
func TestSynthCacheKeyNotAskedOfSay(t *testing.T) {
	w := newPathWorld(t)
	if _, err := New(w.opts("say", "", nil)).Synth(context.Background(), "ci、終わったよ", "tapi", "ja"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(marked(w.self), "cache-key") {
		t.Fatalf("say was asked cache-key: %q", marked(w.self))
	}
}

// The caller's time running out in cache-key is the backend's failure (a
// time-out), not a bare context error: the queue counts it and tries the
// fallback with the same sentence (10.5).
func TestSynthCacheKeyCallerTimeout(t *testing.T) {
	w := newPathWorld(t)
	fake := fakeBackend(t, t.TempDir(), "fake-ckey")
	o := w.opts("vv", "say", map[string]string{"vv": fake})
	o.Timeouts.CacheKey = 5 * time.Second
	e := New(o)
	if err := e.Select(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake+".ckey", []byte("hang"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := e.Synth(ctx, "みんな手が空いたよ", "tapi", "ja")
	var be *Error
	if !errors.As(err, &be) || be.Backend != "vv" || !be.Timeout {
		t.Fatalf("err = %#v (%v), want vv's time-out", err, err)
	}
	if failed, name, s := e.FallbackFor(err); failed != "vv" || name != "say" || s == nil {
		t.Fatalf("FallbackFor = %q %q %v", failed, name, s != nil)
	}
}

// SynthTime and SkipFor: the whole of one call, and from when a sentence is
// too old for the external backend (10.5). No external one: the say's 3
// seconds, and nothing is skipped.
func TestSynthTimeAndSkip(t *testing.T) {
	w := newPathWorld(t)
	vv := fakeBackend(t, t.TempDir(), "fake-ok")
	o := w.opts("say", "", map[string]string{"vv": vv, "ww": vv})
	o.Timeouts = Timeouts{}
	const s = time.Second
	// external: 2 × (synth 10 + stop 1) + cache-key 1
	for _, c := range []struct {
		backend, fallback string
		call, retry       time.Duration
		skipBelow         time.Duration // 0: never
	}{
		{"say", "", 3 * s, 3 * s, 0},
		{"say", "say", 3 * s, 3 * s, 0},
		{"vv", "say", 23 * s, 4 * s, 16 * s}, // 1 + 10 + 1 and the say's 4
		{"vv", "", 23 * s, 4 * s, 0},
		{"say", "vv", 23 * s, 23 * s, 0},
		{"vv", "ww", 23 * s, 23 * s, 0},
	} {
		o.Backend, o.Fallback = c.backend, c.fallback
		e := New(o)
		if call, retry := e.SynthTime(false), e.SynthTime(true); call != c.call || retry != c.retry {
			t.Errorf("%s/%s: %s %s, want %s %s", c.backend, c.fallback, call, retry, c.call, c.retry)
		}
		if err := e.Select(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, left := range []time.Duration{s, 16*s - 1, 16 * s, 30 * s} {
			if got, want := e.SkipFor(left) != nil, left < c.skipBelow; got != want {
				t.Errorf("%s/%s with %s left: skipped %v, want %v", c.backend, c.fallback, left, got, want)
			}
		}
		if c.skipBelow > 0 {
			if !e.Failover() {
				t.Fatal("did not switch")
			}
			if e.SkipFor(s) != nil {
				t.Error("skipped the fallback for itself")
			}
		}
	}
	if marked(vv) == "" || strings.Contains(marked(vv), "synth") {
		t.Errorf("%q", marked(vv))
	}
}

// SkipFor's synth says what the external backend made before (with its
// cache-key as it is now), and runs no synth: a sentence not in the cache is
// the backend's failure, which the fallback is offered for.
func TestSkipForLooksInTheCache(t *testing.T) {
	w := newPathWorld(t)
	fake := fakeBackend(t, t.TempDir(), "fake-ckey")
	os.WriteFile(fake+".ckey", []byte("one\n"), 0o600)
	e := New(w.opts("vv", "say", map[string]string{"vv": fake}))
	ctx := context.Background()
	p, err := e.Synth(ctx, "ci、終わったよ", "tapi", "ja")
	if err != nil {
		t.Fatal(err)
	}
	skip := e.SkipFor(time.Second)
	if skip == nil {
		t.Fatal("not skipped")
	}
	if got, err := skip(ctx, "ci、終わったよ", "tapi", "ja"); err != nil || got != p {
		t.Fatalf("%q %v, want the cached %q", got, err, p)
	}
	fails := func() {
		t.Helper()
		_, err := skip(ctx, "ci、終わったよ", "tapi", "ja")
		if failed, name, s := e.FallbackFor(err); failed != "vv" || name != "say" || s == nil {
			t.Fatalf("%v: %q %q", err, failed, name)
		}
	}
	os.WriteFile(fake+".ckey", []byte("two\n"), 0o600) // other settings: not that WAV
	fails()
	os.WriteFile(fake+".ckey", []byte("exit1"), 0o600)
	fails()
	if n := strings.Count("\n"+marked(fake), "\nsynth "); n != 1 {
		t.Errorf("%d synths, want the first only", n)
	}
}
