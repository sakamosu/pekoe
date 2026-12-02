package main

import (
	"strings"
	"testing"

	"pekoe/internal/hooks"
)

func TestHooksStatusLine(t *testing.T) {
	for _, c := range []struct {
		st   hooks.Status
		want string
	}{
		{hooks.Status{}, "installed in "},
		{hooks.Status{Missing: hooks.Events}, "not installed · run `pekoe hooks install`"},
		{hooks.Status{Missing: []string{"Stop"}}, "partly installed (missing Stop)"},
		{hooks.Status{Broken: []string{"/opt/homebrew/Caskroom/pekoe/0.11.1/bin/pekoe"}}, "installed but broken: /opt/homebrew/Caskroom/pekoe/0.11.1/bin/pekoe is missing · run `pekoe hooks install`"},
	} {
		if got := hooksStatusLine(c.st); !strings.HasPrefix(got, c.want) {
			t.Errorf("hooksStatusLine(%+v) = %q, want prefix %q", c.st, got, c.want)
		}
	}
}
